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
	"github.com/stubbedev/maestro/internal/ui"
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

// role is how the level stands out, as ncu colours it: a major raise
// needs attention, a patch is safe.
func (l raiseLevel) role() ui.Role {
	return [...]ui.Role{ui.RoleSuccess, ui.RoleAccent, ui.RoleHighlight}[l]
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

// unresolved is a raise to a requirement's latest release that does not
// resolve, with why.
type unresolved struct {
	raise
	problems *resolver.ProblemReport
}

// raisePlan is what raise does with each requirement it looked at.
type raisePlan struct {
	raises  []raise
	skipped []skipped
	// heldBack are the raises to latest releases that do not resolve, in
	// place of which raises lists the latest releases that do; kept are
	// those of requirements no newer release of which resolves.
	heldBack, kept []unresolved
	targets        *raiseLookup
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
// A caret constraint has the recommended constraint's version parts, or
// the constraint's own when it has more, so that ^2.5.108 becomes
// ^2.5.120 and never the looser ^2.5.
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
		parts := max(strings.Count(body, ".")+1, c.parts)

		return "^" + strings.Join(numbers[:parts], ".") + flag, true
	case operatorTilde:
		return "~" + strings.Join(numbers[:c.parts], ".") + flag, true
	default:
		return target.PrettyVersion() + c.flag, true
	}
}

// raisesLowerBound is whether the constraint to requires a higher version
// than from does: ^0.21.0 does not raise ^0.21, nor ^4.0 ^4.
func raisesLowerBound(from semver.ConstraintInterface, to string) (bool, error) {
	lowerBound, err := constraintLowerBound(to)
	if err != nil {
		return false, err
	}

	return semver.VersionCompare(lowerBound, from.LowerBound().Version()) > 0, nil
}

// constraintLowerBound is the lowest version the constraint allows.
func constraintLowerBound(constraint string) (string, error) {
	parsed, err := pkg.NewVersionParser().ParseConstraints(constraint)
	if err != nil {
		return "", err
	}

	return parsed.LowerBound().Version(), nil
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

// NewRaiseCommand builds the raise command.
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

A requirement whose latest release does not resolve with the others is raised
to the latest release that does, and kept as it is when no newer release does;
both are reported with the reason.

This command is maestro's own; Composer has no equivalent.
`)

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
	if err := c.partition(in, comp, &plan, locked); err != nil {
		return 0, err
	}
	if err := c.report(out, format, composerJSONPath, plan, reportApply); err != nil {
		return 0, err
	}
	if len(plan.raises) == 0 {
		return 0, nil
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
	targets := &raiseLookup{
		finder:   latestFinder{io: c.IO(), comp: comp, repositorySet: set, platformRepo: platformRepo, platformReqFilter: platformReqFilter, cooldown: cooldown},
		selector: version.NewVersionSelector(set, nil),
		target:   target,
		sources:  map[requirementRef]raiseSource{},
	}
	plan := raisePlan{targets: targets}
	var candidates []raiseSource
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
			candidates = append(candidates, raiseSource{ref, link, form, unaliased(locked), lowerBound})
		}
	}

	names := make([]string, len(candidates))
	for i, cand := range candidates {
		names[i] = cand.ref.name
	}
	lookup := startPhase(c.IO(), "Looking up the latest releases of "+countOf(len(names), "package"), len(names))
	defer lookup.stop()
	lookup.show("fetching package metadata", false)
	if err := preloadLatest(comp, set, names); err != nil {
		return raisePlan{}, err
	}
	lookup.show("checking the update policy (security advisories, filter lists)", false)
	if targets.finder.exclude, err = c.updatePolicyBlocks(in, comp, set, names); err != nil {
		return raisePlan{}, err
	}

	for _, cand := range candidates {
		lookup.show(cand.ref.name, false)
		lookup.advance()
		targets.sources[cand.ref] = cand
		r, skip, err := targets.raiseBelow(cand, "")
		if err != nil {
			return raisePlan{}, err
		}
		if skip != nil {
			plan.skipped = append(plan.skipped, skipped{cand.ref, *skip})

			continue
		}
		if r != nil {
			plan.raises = append(plan.raises, *r)
		}
	}

	lookup.end(ui.CheckOK, "Looked up the latest releases of "+countOf(len(names), "package"))

	return plan, nil
}

// raiseSource is a requirement raise may raise: its link, its
// constraint's form, the version it is raised from and that version's
// numbers.
type raiseSource struct {
	ref        requirementRef
	link       *pkg.Link
	form       raisableConstraint
	locked     pkg.PackageInterface
	lowerBound []string
}

// raiseLookup works out raises: it looks up the release a requirement is
// raised to as show --latest does, and rewrites its constraint for it.
type raiseLookup struct {
	finder   latestFinder
	selector *version.VersionSelector
	target   raiseTarget
	// sources are the requirements looked at, for raiseBelow.
	sources map[requirementRef]raiseSource
}

// raiseBelow is the raise of src to its latest release older than below
// ("" for any): nil when the constraint for that release would not raise
// the requirement, a reason when the requirement is skipped.
func (l *raiseLookup) raiseBelow(src raiseSource, below string) (*raise, *skipReason, error) {
	finder := l.finder
	if below != "" {
		excluded := finder.exclude
		finder.exclude = func(p pkg.PackageInterface) bool {
			return semver.VersionCompare(p.Version(), below) >= 0 || excluded != nil && excluded(p)
		}
	}
	found, err := finder.find(src.locked, false, l.target == raiseMinor, l.target == raisePatch)
	if err != nil {
		return nil, nil, err
	}
	latest := found.latest
	var numbers []string
	ok := latest != nil && !latest.IsDev()
	if ok {
		numbers, ok = versionNumbers(latest.Version())
	}
	if !ok {
		return nil, new(skipNoRelease), nil
	}
	if semver.VersionCompare(latest.Version(), src.link.Constraint().LowerBound().Version()) < 0 {
		return nil, new(skipBehindConstraint), nil
	}
	recommended, err := l.selector.FindRecommendedRequireVersion(latest)
	if err != nil {
		return nil, nil, err
	}
	to, ok := src.form.rewrite(latest, numbers, recommended)
	if !ok {
		return nil, new(skipNoRelease), nil
	}
	raised, err := raisesLowerBound(src.link.Constraint(), to)
	if err != nil || !raised {
		return nil, nil, err
	}

	return &raise{
		requirementRef: src.ref,
		to:             to,
		version:        latest.PrettyVersion(),
		level:          levelBetween(src.lowerBound, numbers),
	}, nil, nil
}

// heldBackBelow is the raise of r, which does not resolve, to the release
// before the oldest its constraint allows: nil when there is none that
// raises the requirement.
func (l *raiseLookup) heldBackBelow(r raise) (*raise, error) {
	below, err := constraintLowerBound(r.to)
	if err != nil {
		return nil, err
	}
	held, skip, err := l.raiseBelow(l.sources[r.requirementRef], below)
	if err != nil || skip != nil {
		return nil, err
	}

	return held, nil
}

// updatePolicyBlocks is whether the update policy blocks a version of one
// of the named packages (security advisories, abandoned packages, filter
// lists), as raise's update would leave it out: the latest release raise
// targets is one the update can install.
func (c *RaiseCommand) updatePolicyBlocks(in console.Input, comp *composer.Composer, set *repository.RepositorySet, names []string) (func(pkg.PackageInterface) bool, error) {
	var versions []pkg.PackageInterface
	for _, name := range names {
		found, err := set.FindPackages(name, nil, 0)
		if err != nil {
			return nil, err
		}
		versions = append(versions, found...)
	}
	install, err := c.installer(in, comp, c.IO(), nil, false)
	if err != nil {
		return nil, err
	}
	allowed, err := install.UpdatePolicyAllows(versions)
	if err != nil {
		return nil, err
	}
	kept := make(map[pkg.PackageInterface]bool, len(allowed))
	for _, p := range allowed {
		kept[p] = true
	}
	blocked := map[string]bool{}
	for _, p := range versions {
		if !kept[p] {
			blocked[policyKey(p)] = true
		}
	}

	return func(p pkg.PackageInterface) bool { return blocked[policyKey(p)] }, nil
}

// policyKey identifies a version across lookups, which may return other
// instances of it.
func policyKey(p pkg.PackageInterface) string {
	_, alias := p.(pkg.Alias)

	return p.Name() + " " + p.Version() + " " + strconv.FormatBool(alias)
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
// held back or kept ones. While the set does not resolve, the raises the
// solver's report involves are set aside; once the rest resolves, each
// raise set aside is tried again on top of it, in order, with the raises
// set aside it involves, and one that still does not resolve is held back
// or kept (holdBack).
func (c *RaiseCommand) partition(in console.Input, comp *composer.Composer, plan *raisePlan, locked bool) error {
	cio := c.IO()
	kept := plan.raises
	var setAside []raise
	resolving := startPhase(cio, "Resolving "+countOf(len(kept), "raised requirement"), 0)
	defer resolving.stop()
	for {
		problems, err := c.resolve(in, comp, kept, locked)
		if err != nil {
			return err
		}
		if problems == nil {
			break
		}
		involved := problems.RequiredPackages()
		rest := slices.DeleteFunc(slices.Clone(kept), func(r raise) bool {
			_, found := slices.BinarySearch(involved, r.name)

			return found
		})
		if len(rest) == len(kept) {
			resolving.end(ui.CheckFailed, "Your requirements do not resolve")
			composer.WriteProblemReport(cio, problems)

			return NewError(ClassRuntime, "Your requirements do not resolve for a reason none of the "+countOf(len(kept), "raised requirement")+" is involved in, see the problems above.")
		}
		for _, r := range kept {
			if !slices.ContainsFunc(rest, func(k raise) bool { return k.name == r.name }) {
				setAside = append(setAside, r)
			}
		}
		resolving.show("Setting aside "+countOf(len(kept)-len(rest), "raised requirement")+" involved in conflicts, resolving the other "+strconv.Itoa(len(rest)), true)
		kept = rest
		resolving.advance()
	}
	if len(setAside) == 0 {
		resolving.end(ui.CheckOK, "Resolved "+countOf(len(kept), "raised requirement")+" together")

		return nil
	}
	resolving.end(ui.CheckWarning, "Resolved "+countOf(len(kept), "raised requirement")+" together, set aside "+strconv.Itoa(len(setAside)))

	retrying := startPhase(cio, "Retrying "+countOf(len(setAside), "raised requirement")+" set aside", len(setAside))
	defer retrying.stop()
	unresolvedBy := map[string]*resolver.ProblemReport{}
	accepted, tried := map[string]bool{}, map[string]bool{}
	for _, r := range setAside {
		if accepted[r.name] {
			continue
		}
		tried[r.name] = true
		retrying.advance()
		group, problems, err := c.retryGroup(in, comp, kept, r, setAside, accepted, locked, retrying)
		if err != nil {
			return err
		}
		if problems != nil {
			unresolvedBy[r.name] = problems

			continue
		}
		for _, g := range group {
			if !tried[g.name] {
				tried[g.name] = true
				retrying.advance()
			}
			accepted[g.name] = true
			delete(unresolvedBy, g.name)
		}
		kept = append(kept, group...)
	}
	var notResolving []unresolved
	for _, r := range setAside {
		if problems, ok := unresolvedBy[r.name]; ok {
			notResolving = append(notResolving, unresolved{r, problems})
		}
	}
	status := ui.CheckOK
	if len(notResolving) > 0 {
		status = ui.CheckWarning
	}
	retrying.end(status, "Retried "+countOf(len(setAside), "raised requirement")+": "+strconv.Itoa(len(setAside)-len(notResolving))+" resolved, "+strconv.Itoa(len(notResolving))+" not")
	if len(notResolving) == 0 {
		return nil
	}

	heldBack, err := c.holdBack(in, comp, plan.targets, kept, notResolving, locked)
	if err != nil {
		return err
	}
	raises := plan.raises[:0]
	for _, r := range plan.raises {
		if held, ok := heldBack[r.name]; ok {
			raises = append(raises, held)
		} else if _, unresolvable := unresolvedBy[r.name]; !unresolvable {
			raises = append(raises, r)
		}
	}
	plan.raises = raises
	for _, u := range notResolving {
		if _, ok := heldBack[u.name]; ok {
			plan.heldBack = append(plan.heldBack, u)
		} else {
			plan.kept = append(plan.kept, u)
		}
	}

	return nil
}

// holdBack raises each requirement whose raise to its latest release does
// not resolve to the latest release that does, on top of kept and of the
// ones held back before it, and returns those raises by name. The
// releases are taken one per constraint they rewrite to, newest first, and
// searched in halves, as a release that resolves is taken to have older
// ones that do too; the one found is always one that resolved. A
// requirement none of whose newer releases resolves is kept as it is.
func (c *RaiseCommand) holdBack(in console.Input, comp *composer.Composer, targets *raiseLookup, kept []raise, notResolving []unresolved, locked bool) (map[string]raise, error) {
	holding := startPhase(c.IO(), "Looking for the latest releases that resolve of "+countOf(len(notResolving), "requirement"), len(notResolving))
	defer holding.stop()
	heldBack := map[string]raise{}
	for _, u := range notResolving {
		holding.advance()
		var older []raise
		for held, err := targets.heldBackBelow(u.raise); held != nil || err != nil; held, err = targets.heldBackBelow(*held) {
			if err != nil {
				return nil, err
			}
			older = append(older, *held)
		}
		newest := len(older)
		for low, high := 0, len(older); low < high; {
			mid := low + (high-low)/2
			holding.show(older[mid].name+" "+older[mid].to, true)
			problems, err := c.resolve(in, comp, append(slices.Clone(kept), older[mid]), locked)
			if err != nil {
				return nil, err
			}
			if problems == nil {
				newest, high = mid, mid
			} else {
				low = mid + 1
			}
		}
		if newest < len(older) {
			heldBack[u.name] = older[newest]
			kept = append(kept, older[newest])
		}
	}
	status := ui.CheckOK
	if len(heldBack) < len(notResolving) {
		status = ui.CheckWarning
	}
	holding.end(status, "Held back "+countOf(len(heldBack), "raise")+" to the latest releases that resolve, kept "+strconv.Itoa(len(notResolving)-len(heldBack))+" requirements as they are")

	return heldBack, nil
}

// retryGroup tries r, set aside, on top of kept. While it does not
// resolve, the raises set aside and not accepted yet that the solver's
// problems involve join it, so that raises which only resolve together
// (a library's new major and the packages that need it) are raised
// together. It returns the group that resolves, or the problems of the
// last group tried when no other raise is involved.
func (c *RaiseCommand) retryGroup(in console.Input, comp *composer.Composer, kept []raise, r raise, setAside []raise, accepted map[string]bool, locked bool, retrying *raisePhase) ([]raise, *resolver.ProblemReport, error) {
	group := []raise{r}
	retrying.show(r.name+" "+r.to, true)
	for {
		problems, err := c.resolve(in, comp, slices.Concat(kept, group), locked)
		if err != nil || problems == nil {
			return group, nil, err
		}
		involved := problems.RequiredPackages()
		var joining []raise
		for _, s := range setAside {
			_, found := slices.BinarySearch(involved, s.name)
			if found && !accepted[s.name] && !slices.ContainsFunc(group, func(g raise) bool { return g.name == s.name }) {
				joining = append(joining, s)
			}
		}
		if len(joining) == 0 {
			return nil, problems, nil
		}
		group = append(group, joining...)
		retrying.show(r.name+" "+r.to+" together with "+strings.Join(raiseNames(joining), ", "), true)
	}
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}

	return strconv.Itoa(n) + " " + noun + "s"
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

// resolve resolves the update of raises on comp without changing
// anything: nil when they resolve, else the report of why not. The raises
// override comp's root requirements for the resolution only.
func (c *RaiseCommand) resolve(in console.Input, comp *composer.Composer, raises []raise, locked bool) (*resolver.ProblemReport, error) {
	if len(raises) == 0 {
		return nil, nil
	}
	root := comp.Package()
	defer saveRootRequirements(root).restore(root)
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
		if err := overrideRootRequirements(root, section, requirements); err != nil {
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

// rootRequirements is what overrideRootRequirements changes of a root
// package.
type rootRequirements struct {
	requires, devRequires      pkg.Links
	references, stabilityFlags *php.Array
}

func saveRootRequirements(root pkg.RootPackageInterface) rootRequirements {
	return rootRequirements{
		requires:       root.Requires(),
		devRequires:    root.DevRequires(),
		references:     root.References(),
		stabilityFlags: root.StabilityFlags(),
	}
}

func (s rootRequirements) restore(root pkg.RootPackageInterface) {
	root.SetRequires(s.requires)
	root.SetDevRequires(s.devRequires)
	root.SetReferences(s.references)
	root.SetStabilityFlags(s.stabilityFlags)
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
)

func (m reportMode) heading() string {
	switch m {
	case reportApply:
		return " will be updated with:"
	default:
		return " would be updated with:"
	}
}

// report writes plan: as JSON to stdout, or as a table of the raises to
// stdout and the skipped, held back and kept requirements to stderr.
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
		cio.WriteError(marked(cio, ui.CheckWarning, ui.RoleNotice.Wrap("Skipped"))+" "+s.label()+": "+s.constraint+" "+s.reason.describe()+".", true, io.Normal)
	}
	for _, u := range plan.heldBack {
		held := plan.raises[slices.IndexFunc(plan.raises, func(r raise) bool { return r.requirementRef == u.requirementRef })]
		cio.WriteError(marked(cio, ui.CheckWarning, ui.RoleNotice.Wrap("Held back"))+" "+u.label()+": "+u.constraint+" => "+u.level.role().Wrap(u.to)+" does not resolve, raising to "+held.level.role().Wrap(held.to)+", the latest release that does.", true, io.Normal)
		composer.WriteProblemReport(cio, u.problems)
	}
	for _, u := range plan.kept {
		cio.WriteError(marked(cio, ui.CheckWarning, ui.RoleNotice.Wrap("Kept"))+" "+u.label()+" at "+u.constraint+": "+u.level.role().Wrap(u.to)+" does not resolve, nor does any smaller raise.", true, io.Normal)
		composer.WriteProblemReport(cio, u.problems)
	}
	if len(plan.raises) == 0 {
		cio.Write(ui.RoleSuccess.Wrap("No requirements to raise in "+composerJSONPath+"."), true, io.Normal)

		return nil
	}
	cio.Write(ui.RoleSuccess.Wrap(composerJSONPath+mode.heading()), true, io.Normal)
	rows := make([]any, len(plan.raises))
	counts := make([]ui.Count, raiseLevelMajor+1)
	for i, r := range plan.raises {
		role := r.level.role()
		rows[i] = []any{ui.RolePackage.Wrap(r.name), ui.RoleMuted.Wrap(r.section), r.constraint + " => " + role.Wrap(r.to), role.Wrap(r.level.String())}
		counts[r.level].N++
	}
	if err := c.RenderTable(rows, out); err != nil {
		return err
	}
	for l := range counts {
		counts[l].Noun = raiseLevel(l).String() + " raise"
	}
	slices.Reverse(counts)
	cio.Write(ui.Tally("Raises", counts...), true, io.Normal)

	return nil
}

// marked is text after status's glyph on a decorated output, else text.
func marked(cio io.IO, status ui.CheckStatus, text string) string {
	if !cio.IsDecorated() {
		return text
	}

	return status.Mark() + " " + text
}

// label is the requirement's name and section, as reports show them.
func (r requirementRef) label() string {
	return ui.RolePackage.Wrap(r.name) + " " + ui.RoleMuted.Wrap("("+r.section+")")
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

	return php.ArrayOf("raises", php.ListOf(raises...), "skipped", php.ListOf(skips...), "held-back", unresolvedList(p.heldBack), "kept", unresolvedList(p.kept))
}

// unresolvedList is the raises that do not resolve, each with its
// problems.
func unresolvedList(raises []unresolved) *php.Array {
	list := make([]any, len(raises))
	for i, u := range raises {
		a := u.toArray()
		a.Set("problems", strings.TrimSpace(u.problems.String()))
		list[i] = a
	}

	return php.ListOf(list...)
}

func (r raise) toArray() *php.Array {
	return php.ArrayOf("name", r.name, "section", r.section, "from", r.constraint, "to", r.to, "version", r.version, "level", r.level.String())
}
