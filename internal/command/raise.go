// maestro's own raise command (docs/PORTING.md deviation 10): it moves
// composer.json's requirements to the latest releases, across major
// versions, and resolves and installs them in one update.

package command

import (
	"errors"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/stubbedev/maestro/internal/composer"
	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/eventdispatcher"
	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/json"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/pkg/version"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/resolver"
	"github.com/stubbedev/maestro/internal/semver"
	"github.com/stubbedev/maestro/internal/util"
)

func init() {
	registerCommand(OrderRaise, func() console.Commander { return NewRaiseCommand() })
}

// raiseTarget is how far raise moves a requirement: to the latest
// release, or the latest within its major or minor version.
type raiseTarget int

const (
	raiseLatest raiseTarget = iota
	raiseMinor
	raisePatch
)

var raiseTargetNames = []string{"latest", "minor", "patch"}

func parseRaiseTarget(name string) (raiseTarget, error) {
	i := slices.Index(raiseTargetNames, name)
	if i < 0 {
		return 0, NewError(ClassInvalidArgument, `Invalid --target value "`+name+`", use one of "`+strings.Join(raiseTargetNames, `", "`)+`".`)
	}

	return raiseTarget(i), nil
}

// raiseLevel is the most significant version part a raise changes.
type raiseLevel int

const (
	raiseLevelPatch raiseLevel = iota
	raiseLevelMinor
	raiseLevelMajor
)

func (l raiseLevel) String() string {
	return [...]string{"patch", "minor", "major"}[l]
}

// skipReason is why a requirement is left as it is.
type skipReason int

const (
	skipNotInstalled skipReason = iota
	skipUnsupportedConstraint
	skipNoRelease
	skipBehindConstraint
)

func (r skipReason) code() string {
	return [...]string{"not-installed", "unsupported-constraint", "no-release", "behind-constraint"}[r]
}

func (r skipReason) describe() string {
	return [...]string{
		"is neither locked nor installed",
		"is not a caret, tilde or exact version constraint",
		"has no installable release with a numeric version",
		"is ahead of the newest installable release",
	}[r]
}

// requirementRef is one requirement of composer.json.
type requirementRef struct {
	name, section, constraint string
}

// raise is one requirement moved to a newer release.
type raise struct {
	requirementRef
	to      string
	version string
	level   raiseLevel
}

// skipped is a requirement raise leaves as it is.
type skipped struct {
	requirementRef
	reason skipReason
}

// blocked is a raise that does not resolve, with why.
type blocked struct {
	raise
	problems *resolver.ProblemReport
}

// raisePlan is what raise does with each requirement it looked at.
type raisePlan struct {
	raises  []raise
	skipped []skipped
	blocked []blocked
}

// constraintOperator is the operator of a constraint raise can rewrite.
type constraintOperator int

const (
	operatorExact constraintOperator = iota
	operatorCaret
	operatorTilde
)

// raisableConstraint is a constraint raise rewrites: an operator, a
// version of one to four numeric parts and an optional stability flag.
type raisableConstraint struct {
	operator constraintOperator
	parts    int
	flag     string
}

var raisableConstraintRegexp = regexp.MustCompile(`^([\^~]?)v?(\d+(?:\.\d+){0,3})(@[a-zA-Z]+)?$`)

func parseRaisableConstraint(constraint string) (raisableConstraint, bool) {
	m := raisableConstraintRegexp.FindStringSubmatch(strings.TrimSpace(constraint))
	if m == nil {
		return raisableConstraint{}, false
	}
	operator := operatorExact
	switch m[1] {
	case "^":
		operator = operatorCaret
	case "~":
		operator = operatorTilde
	}

	return raisableConstraint{operator: operator, parts: strings.Count(m[2], ".") + 1, flag: m[3]}, true
}

// rewrite is the constraint of the same form that requires target, whose
// normalized version's numeric parts are numbers; recommended is
// VersionSelector::findRecommendedRequireVersion's constraint for target.
func (c raisableConstraint) rewrite(target pkg.PackageInterface, numbers []string, recommended string) (string, bool) {
	body, stability, _ := strings.Cut(recommended, "@")
	flag := c.flag
	if flag == "" && stability != "" {
		flag = "@" + stability
	}
	switch c.operator {
	case operatorCaret:
		if !strings.HasPrefix(body, "^") {
			return "", false
		}

		return body + flag, true
	case operatorTilde:
		return "~" + strings.Join(numbers[:c.parts], ".") + flag, true
	default:
		return target.PrettyVersion() + c.flag, true
	}
}

// versionNumbers are the four numeric parts of a normalized version, as in
// "3.1.4.0-beta1"; false for a dev version.
func versionNumbers(normalized string) ([]string, bool) {
	numeric, _, _ := strings.Cut(normalized, "-")
	parts := strings.Split(numeric, ".")
	if len(parts) != 4 {
		return nil, false
	}
	for _, part := range parts {
		if _, err := strconv.ParseUint(part, 10, 64); err != nil {
			return nil, false
		}
	}

	return parts, true
}

// levelBetween is the level of the jump from the numeric parts from to to.
func levelBetween(from, to []string) raiseLevel {
	switch {
	case from[0] != to[0]:
		return raiseLevelMajor
	case from[1] != to[1]:
		return raiseLevelMinor
	default:
		return raiseLevelPatch
	}
}

// RaiseCommand moves composer.json's requirements to their latest releases.
type RaiseCommand struct{ *BaseCommand }

// PHPClass implements php.Classer.
func (*RaiseCommand) PHPClass() string { return `Maestro\Command\RaiseCommand` }

// NewRaiseCommand builds the raise command, hidden from list and help.
func NewRaiseCommand() *RaiseCommand {
	c := &RaiseCommand{BaseCommand: NewBaseCommand("")}
	c.SetImpl(c)
	c.SetName("raise").
		SetDescription("Raises your composer.json requirements to the latest releases, including new major versions, and installs them").
		SetDefinitionItems(
			console.MustArgument("packages", console.ArgumentIsArray|console.ArgumentOptional, "Optional package name(s) to restrict which packages are raised.", nil).WithSuggestFunc(c.SuggestRootRequirement()),
			optionWithSuggestions("target", "t", console.OptionValueRequired, `How far to raise: "latest" (default), "minor" (stay within the current major version) or "patch" (stay within the current minor version).`, "latest", raiseTargetNames...),
			console.MustOption("dev-only", "D", console.OptionValueNone, `Only raise requirements in "require-dev".`, nil),
			console.MustOption("no-dev-only", "R", console.OptionValueNone, `Only raise requirements in "require".`, nil),
			console.MustOption("skip-blocked", "", console.OptionValueNone, "Leave out the raises that do not resolve together with the others and install the rest.", nil),
			console.MustOption("dry-run", "", console.OptionValueNone, "Outputs the raises, but will not change anything.", nil),
			formatOption("Format of the output: text or json", "text", jsonTextFormats),
			console.MustOption("ignore-platform-req", "", console.OptionValueRequired|console.OptionValueIsArray, "Ignore a specific platform requirement (php & ext- packages).", nil),
			console.MustOption("ignore-platform-reqs", "", console.OptionValueNone, "Ignore all platform requirements (php & ext- packages).", nil),
		).
		SetHelp(`The <info>raise</info> command moves your composer.json requirements to the latest
releases, including new major versions, then resolves and installs them in one
update, like <info>require --with-all-dependencies</info>. Platform requirements are left alone.

Each constraint keeps its operator: <comment>^1.2</comment> becomes <comment>^3.1</comment>, <comment>~1.2</comment> becomes <comment>~3.1</comment> and an
exact <comment>1.2.3</comment> becomes <comment>3.1.0</comment>. Other constraints (ranges, <comment>||</comment>, wildcards,
branches, aliases) are reported and left as they are.

When the raised requirements do not resolve together, nothing changes and the
raises that block are reported with the reason; <info>--skip-blocked</info> installs the
others instead.

This command is maestro's own; Composer has no equivalent.
`)
	c.SetUnlisted()

	return c
}

// Execute runs raise.
func (c *RaiseCommand) Execute(in console.Input, out console.Output) (int, error) {
	target, err := parseRaiseTarget(console.StringOption(in, "target"))
	if err != nil {
		return 0, err
	}
	format := console.StringOption(in, "format")
	if !slices.Contains(jsonTextFormats.Names(), format) {
		return 0, NewError(ClassInvalidArgument, `Unsupported format "`+format+`". See help for supported formats.`)
	}
	pattern, err := requirementFilter(console.StringsArgument(in, "packages"))
	if err != nil {
		return 0, err
	}

	comp, err := c.RequireComposer(nil, nil)
	if err != nil {
		return 0, err
	}
	var sections []string
	if !console.BoolOption(in, "dev-only") {
		sections = append(sections, "require")
	}
	if !console.BoolOption(in, "no-dev-only") {
		sections = append(sections, "require-dev")
	}
	plan, err := c.plan(in, comp, target, sections, pattern)
	if err != nil {
		return 0, err
	}

	composerJSONPath, err := composer.GetComposerFile()
	if err != nil {
		return 0, err
	}
	if console.BoolOption(in, "dry-run") || len(plan.raises) == 0 {
		return 0, c.report(out, format, composerJSONPath, plan, reportDryRun)
	}

	locked, err := comp.Locker().IsLocked()
	if err != nil {
		return 0, err
	}
	if err := c.partition(in, &plan, locked); err != nil {
		return 0, err
	}
	if len(plan.blocked) > 0 && (!console.BoolOption(in, "skip-blocked") || len(plan.raises) == 0) {
		return 1, c.report(out, format, composerJSONPath, plan, reportBlocked)
	}
	if err := c.report(out, format, composerJSONPath, plan, reportApply); err != nil {
		return 0, err
	}

	return c.apply(in, out, composerJSONPath, plan.raises, locked)
}

// baseRepository is the repository holding the versions requirements are
// raised from: the lock file's, which must be up to date with
// composer.json, else the installed packages.
func baseRepository(comp *composer.Composer) (repository.RepositoryInterface, error) {
	locker := comp.Locker()
	locked, err := locker.IsLocked()
	if err != nil {
		return nil, err
	}
	if !locked {
		return comp.RepositoryManager().LocalRepository(), nil
	}
	fresh, err := locker.IsFresh()
	if err != nil {
		return nil, err
	}
	if !fresh {
		return nil, NewError(ClassRuntime, "The lock file is not up to date with the latest changes in composer.json. Run the appropriate `update` to fix that before you use the `raise` command.")
	}

	return lockedRepository(locker.LockedRepository(true))
}

// plan works out the raise of every requirement of sections matching
// pattern (nil for all), platform requirements excepted.
func (c *RaiseCommand) plan(in console.Input, comp *composer.Composer, target raiseTarget, sections []string, pattern *php.Regexp) (raisePlan, error) {
	base, err := baseRepository(comp)
	if err != nil {
		return raisePlan{}, err
	}
	platformReqFilter, err := c.PlatformRequirementFilter(in)
	if err != nil {
		return raisePlan{}, err
	}
	platformOverrides, err := comp.Config().Get("platform", 0)
	if err != nil {
		return raisePlan{}, err
	}
	overrides, _ := platformOverrides.(*php.Array)
	platformRepo, err := c.newPlatformRepository(overrides)
	if err != nil {
		return raisePlan{}, err
	}
	cooldown, err := c.GetBlockingCooldownPolicy(comp.Config(), in)
	if err != nil {
		return raisePlan{}, err
	}
	set, err := latestRepositorySet(comp)
	if err != nil {
		return raisePlan{}, err
	}
	finder := latestFinder{io: c.IO(), comp: comp, repositorySet: set, platformRepo: platformRepo, platformReqFilter: platformReqFilter, cooldown: cooldown}

	type candidate struct {
		ref        requirementRef
		link       *pkg.Link
		form       raisableConstraint
		locked     pkg.PackageInterface
		lowerBound []string
	}
	var plan raisePlan
	var candidates []candidate
	for _, section := range sections {
		for name, link := range rootLinks(comp.Package(), section).All() {
			if pkg.IsPlatformPackage(name) {
				continue
			}
			if pattern != nil {
				ok, err := pattern.IsMatch(name)
				if err != nil {
					return raisePlan{}, err
				}
				if !ok {
					continue
				}
			}
			constraint, err := link.PrettyConstraint()
			if err != nil {
				return raisePlan{}, err
			}
			ref := requirementRef{name: name, section: section, constraint: constraint}
			form, ok := parseRaisableConstraint(constraint)
			if !ok {
				plan.skipped = append(plan.skipped, skipped{ref, skipUnsupportedConstraint})

				continue
			}
			lowerBound, ok := versionNumbers(link.Constraint().LowerBound().Version())
			if !ok {
				plan.skipped = append(plan.skipped, skipped{ref, skipUnsupportedConstraint})

				continue
			}
			locked, err := base.FindPackage(name, nil)
			if err != nil {
				return raisePlan{}, err
			}
			if locked == nil {
				plan.skipped = append(plan.skipped, skipped{ref, skipNotInstalled})

				continue
			}
			candidates = append(candidates, candidate{ref, link, form, unaliased(locked), lowerBound})
		}
	}

	names := make([]string, len(candidates))
	for i, cand := range candidates {
		names[i] = cand.ref.name
	}
	if err := preloadLatest(comp, set, names); err != nil {
		return raisePlan{}, err
	}

	selector := version.NewVersionSelector(set, nil)
	for _, cand := range candidates {
		found, err := finder.find(cand.locked, false, target == raiseMinor, target == raisePatch)
		if err != nil {
			return raisePlan{}, err
		}
		latest := found.latest
		var numbers []string
		ok := latest != nil && !latest.IsDev()
		if ok {
			numbers, ok = versionNumbers(latest.Version())
		}
		if !ok {
			plan.skipped = append(plan.skipped, skipped{cand.ref, skipNoRelease})

			continue
		}
		if semver.VersionCompare(latest.Version(), cand.link.Constraint().LowerBound().Version()) < 0 {
			plan.skipped = append(plan.skipped, skipped{cand.ref, skipBehindConstraint})

			continue
		}
		recommended, err := selector.FindRecommendedRequireVersion(latest)
		if err != nil {
			return raisePlan{}, err
		}
		to, ok := cand.form.rewrite(latest, numbers, recommended)
		if !ok {
			plan.skipped = append(plan.skipped, skipped{cand.ref, skipNoRelease})

			continue
		}
		if to == cand.ref.constraint {
			continue
		}
		plan.raises = append(plan.raises, raise{
			requirementRef: cand.ref,
			to:             to,
			version:        latest.PrettyVersion(),
			level:          levelBetween(cand.lowerBound, numbers),
		})
	}

	return plan, nil
}

// unaliased is p, or the package p aliases.
func unaliased(p pkg.PackageInterface) pkg.PackageInterface {
	for {
		a, ok := p.(pkg.Alias)
		if !ok {
			return p
		}
		p = a.AliasOf()
	}
}

// partition moves the raises of plan that keep the set from resolving to
// its blocked ones: first those that do not resolve on their own, then,
// in order, those that do not resolve with the raises kept before them.
func (c *RaiseCommand) partition(in console.Input, plan *raisePlan, locked bool) error {
	problems, err := c.resolve(in, plan.raises, locked)
	if err != nil || problems == nil {
		return err
	}

	var alone []raise
	for _, r := range plan.raises {
		problems, err := c.resolve(in, []raise{r}, locked)
		if err != nil {
			return err
		}
		if problems != nil {
			plan.blocked = append(plan.blocked, blocked{r, problems})

			continue
		}
		alone = append(alone, r)
	}

	problems, err = c.resolve(in, alone, locked)
	if err != nil {
		return err
	}
	if problems == nil {
		plan.raises = alone

		return nil
	}
	plan.raises = nil
	for _, r := range alone {
		problems, err := c.resolve(in, append(slices.Clone(plan.raises), r), locked)
		if err != nil {
			return err
		}
		if problems != nil {
			plan.blocked = append(plan.blocked, blocked{r, problems})

			continue
		}
		plan.raises = append(plan.raises, r)
	}

	return nil
}

// freshComposer is a new Composer instance read from composer.json, the
// plugins of the previous one deactivated first.
func (c *RaiseCommand) freshComposer() (*composer.Composer, error) {
	if c.composer != nil {
		if err := deactivateInstalledPlugins(c.composer); err != nil {
			return nil, err
		}
	}
	if err := c.ResetComposer(); err != nil {
		return nil, err
	}

	return c.RequireComposer(nil, nil)
}

// resolve resolves the update of raises without changing anything: nil
// when they resolve, else the report of why not.
func (c *RaiseCommand) resolve(in console.Input, raises []raise, locked bool) (*resolver.ProblemReport, error) {
	if len(raises) == 0 {
		return nil, nil
	}
	comp, err := c.freshComposer()
	if err != nil {
		return nil, err
	}
	for _, section := range []string{"require", "require-dev"} {
		requirements := php.NewArray()
		for _, r := range raises {
			if r.section == section {
				requirements.Set(r.name, r.to)
			}
		}
		if requirements.Len() == 0 {
			continue
		}
		if err := overrideRootRequirements(comp.Package(), section, requirements); err != nil {
			return nil, err
		}
	}

	install, err := c.installer(in, comp, io.NewNullIO(), raises, locked)
	if err != nil {
		return nil, err
	}
	install.SetDryRun(true).SetInstall(false).SetAudit(false)
	status, err := install.Run()
	if err != nil {
		return nil, err
	}
	if status == 0 {
		return nil, nil
	}
	if problems := install.Problems(); problems != nil {
		return problems, nil
	}

	return nil, NewError(ClassRuntime, "Resolving the raised requirements of "+strings.Join(raiseNames(raises), " ")+" failed with exit code "+strconv.Itoa(status)+".")
}

func raiseNames(raises []raise) []string {
	names := make([]string, len(raises))
	for i, r := range raises {
		names[i] = r.name
	}

	return names
}

// installer is the Installer of raise's update: the raised packages and
// all their dependencies, as require --with-all-dependencies updates them.
func (c *RaiseCommand) installer(in console.Input, comp *composer.Composer, out io.IO, raises []raise, locked bool) (*composer.Installer, error) {
	cfg := comp.Config()
	install, err := composer.CreateInstaller(out, comp)
	if err != nil {
		return nil, err
	}
	installPreference, err := c.PreferredInstallOptions(cfg, in, false)
	if err != nil {
		return nil, err
	}
	platformFilter, err := c.PlatformRequirementFilter(in)
	if err != nil {
		return nil, err
	}
	policyConfig, err := c.CreatePolicyConfig(cfg, in)
	if err != nil {
		return nil, err
	}
	auditConfig, err := c.CreateAuditConfig(in)
	if err != nil {
		return nil, err
	}
	optimize, err := configTruthy(cfg, "optimize-autoloader")
	if err != nil {
		return nil, err
	}
	authoritative, err := configTruthy(cfg, "classmap-authoritative")
	if err != nil {
		return nil, err
	}
	apcu, err := configTruthy(cfg, "apcu-autoloader")
	if err != nil {
		return nil, err
	}

	install.
		SetInstallPreference(installPreference).
		SetDevMode(true).
		SetOptimizeAutoloader(optimize).
		SetClassMapAuthoritative(authoritative).
		SetApcuAutoloader(apcu, nil).
		SetUpdate(true).
		SetPlatformRequirementFilter(platformFilter).
		SetPolicyConfig(policyConfig).
		SetAuditConfig(auditConfig)
	if _, err := install.SetUpdateAllowTransitiveDependencies(resolver.UpdateListedWithTransitiveDeps); err != nil {
		return nil, err
	}
	if locked {
		install.SetUpdateAllowList(raiseNames(raises))
	}

	return install, nil
}

// apply writes raises to composer.json and runs their update; when the
// update fails or is interrupted, composer.json and composer.lock are
// restored.
func (c *RaiseCommand) apply(in console.Input, out console.Output, composerJSONPath string, raises []raise, locked bool) (int, error) {
	cio := c.IO()
	snapshot, err := snapshotComposerFiles(composerJSONPath)
	if err != nil {
		return 0, err
	}
	restore := func() error {
		cio.WriteError("\n<error>Installation failed, reverting "+composerJSONPath+" and "+snapshot.lockPath+" to their original content.</error>", true, io.Normal)

		return snapshot.restore()
	}
	unregister := handleAbortSignals(cio, restore)
	defer unregister()

	composerJSON, err := json.NewFile(composerJSONPath, nil, nil)
	if err != nil {
		return 0, err
	}
	updates := make([]requirementUpdate, len(raises))
	for i, r := range raises {
		updates[i] = requirementUpdate{key: r.section, pkg: r.name, version: r.to}
	}
	if err := writeRequirementUpdates(composerJSON, updates); err != nil {
		return 0, errors.Join(err, snapshot.restore())
	}

	comp, err := c.freshComposer()
	if err != nil {
		return 0, errors.Join(err, snapshot.restore())
	}
	cio.WriteError("<info>Running composer update "+strings.Join(raiseNames(raises), " ")+" --with-all-dependencies</info>", true, io.Normal)
	commandEvent := eventdispatcher.NewCommandEvent(eventdispatcher.PluginCommand, "raise", in, out, nil, nil)
	if _, err := comp.EventDispatcher().Dispatch(commandEvent.Name(), commandEvent); err != nil {
		return 0, errors.Join(err, restore())
	}
	install, err := c.installer(in, comp, cio, raises, locked)
	if err != nil {
		return 0, errors.Join(err, restore())
	}
	status, err := install.Run()
	if err != nil {
		return 0, errors.Join(err, restore())
	}
	if status != 0 && status != composer.ErrorAuditFailed {
		return status, restore()
	}

	return status, nil
}

// composerFilesSnapshot is composer.json and composer.lock as they were
// before a change; lock is nil when there was no lock file.
type composerFilesSnapshot struct {
	jsonPath, lockPath string
	json, lock         []byte
}

func snapshotComposerFiles(jsonPath string) (composerFilesSnapshot, error) {
	s := composerFilesSnapshot{jsonPath: jsonPath, lockPath: composer.GetLockFile(jsonPath)}
	var err error
	if s.json, err = os.ReadFile(jsonPath); err != nil {
		return s, &util.ErrorException{Message: "Unable to read " + jsonPath + ": " + err.Error()}
	}
	if s.lock, err = os.ReadFile(s.lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return s, &util.ErrorException{Message: "Unable to read " + s.lockPath + ": " + err.Error()}
	}

	return s, nil
}

// restore writes the files back as they were, removing a lock file that
// did not exist.
func (s composerFilesSnapshot) restore() error {
	if _, err := util.SafeFilePutContents(s.jsonPath, s.json); err != nil {
		return &util.ErrorException{Message: "Unable to restore " + s.jsonPath + ": " + err.Error()}
	}
	if s.lock == nil {
		if err := os.Remove(s.lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return &util.ErrorException{Message: "Unable to remove " + s.lockPath + ": " + err.Error()}
		}

		return nil
	}
	if _, err := util.SafeFilePutContents(s.lockPath, s.lock); err != nil {
		return &util.ErrorException{Message: "Unable to restore " + s.lockPath + ": " + err.Error()}
	}

	return nil
}

// reportMode is what happens with the raises a report lists.
type reportMode int

const (
	reportDryRun reportMode = iota
	reportApply
	reportBlocked
)

func (m reportMode) heading() string {
	switch m {
	case reportApply:
		return " will be updated with:"
	case reportBlocked:
		return " has not been changed; with --skip-blocked it would be updated with:"
	default:
		return " would be updated with:"
	}
}

// report writes plan: as JSON to stdout, or as a table of the raises to
// stdout and the skipped and blocked requirements to stderr.
func (c *RaiseCommand) report(out console.Output, format, composerJSONPath string, plan raisePlan, mode reportMode) error {
	cio := c.IO()
	if format == "json" {
		encoded, err := json.EncodeDefault(plan.toArray())
		if err != nil {
			return err
		}
		cio.Write(encoded, true, io.Normal)

		return nil
	}

	for _, s := range plan.skipped {
		cio.WriteError("<warning>Skipped "+s.name+" ("+s.section+"): "+s.constraint+" "+s.reason.describe()+".</warning>", true, io.Normal)
	}
	for _, b := range plan.blocked {
		cio.WriteError("<error>Blocked "+b.name+" ("+b.section+"): "+b.constraint+" => "+b.to+" does not resolve.</error>", true, io.Normal)
		composer.WriteProblemReport(cio, b.problems)
	}
	if len(plan.raises) == 0 {
		cio.Write("<info>No requirements to raise in "+composerJSONPath+".</info>", true, io.Normal)

		return nil
	}
	cio.Write("<info>"+composerJSONPath+mode.heading()+"</info>", true, io.Normal)
	rows := make([]any, len(plan.raises))
	for i, r := range plan.raises {
		rows[i] = []any{r.name, r.section, r.constraint + " => " + r.to, r.level.String()}
	}

	return c.RenderTable(rows, out)
}

func (p raisePlan) toArray() *php.Array {
	raises := make([]any, len(p.raises))
	for i, r := range p.raises {
		raises[i] = r.toArray()
	}
	skips := make([]any, len(p.skipped))
	for i, s := range p.skipped {
		skips[i] = php.ArrayOf("name", s.name, "section", s.section, "constraint", s.constraint, "reason", s.reason.code())
	}
	blocks := make([]any, len(p.blocked))
	for i, b := range p.blocked {
		a := b.toArray()
		a.Set("problems", strings.TrimSpace(b.problems.String()))
		blocks[i] = a
	}

	return php.ArrayOf("raises", php.ListOf(raises...), "skipped", php.ListOf(skips...), "blocked", php.ListOf(blocks...))
}

func (r raise) toArray() *php.Array {
	return php.ArrayOf("name", r.name, "section", r.section, "from", r.constraint, "to", r.to, "version", r.version, "level", r.level.String())
}
