// Ports src/Composer/Advisory/Auditor.php.

package advisory

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/filterlist"
	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/json"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/pkg/dumper"
	"github.com/stubbedev/maestro/internal/policy"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/ui"
	"github.com/stubbedev/maestro/internal/util"
)

// Auditor::FORMAT_*.
const (
	FormatTable   = "table"
	FormatPlain   = "plain"
	FormatJSON    = "json"
	FormatSummary = "summary"
)

// Formats is Auditor::FORMATS and the surface each is on: the table is
// for people, the others are parsed. Treat it as read-only.
var Formats = ui.Formats{
	{Name: FormatTable, Surface: ui.Free},
	{Name: FormatPlain, Surface: ui.Frozen},
	{Name: FormatJSON, Surface: ui.Frozen},
	{Name: FormatSummary, Surface: ui.Frozen},
}

// Auditor::ABANDONED_* (deprecated aliases of the policy.Audit* values).
const (
	AbandonedIgnore = policy.AuditIgnore
	AbandonedReport = policy.AuditReport
	AbandonedFail   = policy.AuditFail
)

// Auditor::STATUS_*: the audit result.
const (
	StatusOK     = 0
	StatusFailed = 1
)

// RepositorySet is the part of Composer\Repository\RepositorySet the
// Auditor uses; *repository.RepositorySet implements it.
type RepositorySet interface {
	GetMatchingSecurityAdvisories(packages []pkg.PackageInterface, allowPartial, ignoreUnreachable bool) (repository.SecurityAdvisoriesResult, error)
}

var _ RepositorySet = (*repository.RepositorySet)(nil)

// Advisories is array<string, list<PartialSecurityAdvisory>>: package
// name => advisories.
type Advisories = repository.NameMap[[]Advisory]

// Auditor ports Composer\Advisory\Auditor.
type Auditor struct {
	// CooldownAuditor reports the packages still within the cooldown; nil is
	// a new CooldownAuditor(), as new Auditor() takes it.
	CooldownAuditor *CooldownAuditor
	OSV             *OSV
}

// NewAuditor ports new Auditor(...): a nil cooldownAuditor is a new
// CooldownAuditor().
func NewAuditor(cooldownAuditor *CooldownAuditor) Auditor {
	return Auditor{CooldownAuditor: cooldownAuditor}
}

// cooldownAuditor is $this->cooldownAuditor.
func (a Auditor) cooldownAuditor() *CooldownAuditor {
	if a.CooldownAuditor == nil {
		return &CooldownAuditor{}
	}

	return a.CooldownAuditor
}

func (a Auditor) MatchingAdvisories(repoSet RepositorySet, packages []pkg.PackageInterface, allowPartial, ignoreUnreachable bool) (repository.SecurityAdvisoriesResult, error) {
	if a.OSV == nil {
		return repoSet.GetMatchingSecurityAdvisories(packages, allowPartial, ignoreUnreachable)
	}

	result, err := repoSet.GetMatchingSecurityAdvisories(packages, false, ignoreUnreachable)
	if err != nil {
		return result, err
	}
	found, err := a.OSV.Advisories(repository.AdvisoryConstraintMap(packages), result.Advisories)
	if transport, ok := errors.AsType[*util.TransportError](err); ok && ignoreUnreachable {
		result.UnreachableRepos = append(result.UnreachableRepos, transport.Error())

		return result, nil
	}
	if err != nil {
		return result, err
	}
	result.Advisories = mergeAdvisories(result.Advisories, found)

	return result, nil
}

func mergeAdvisories(advisories, more *Advisories) *Advisories {
	if more.Len() == 0 {
		return advisories
	}
	merged := &Advisories{}
	for name, list := range advisories.All() {
		merged.Set(name, list)
	}
	for name, list := range more.All() {
		existing, _ := merged.Get(name)
		merged.Set(name, append(slices.Clip(existing), list...))
	}
	names := merged.Keys()
	php.SortSlice(names, func(a, b string) int { return php.Compare(a, b) })
	sorted := &Advisories{}
	for _, name := range names {
		list, _ := merged.Get(name)
		sorted.Set(name, list)
	}

	return sorted
}

// Audit ports audit: it reports the advisories, abandoned packages and
// filter list matches of the packages in format (one of the Format*
// values), and returns StatusOK or StatusFailed. Advisories are not looked
// up when the advisories policy ignores them, and are reported as errors
// only when it fails on them and not warningOnly. filterListProviderSet
// may be nil (null).
func (a Auditor) Audit(out io.IO, repoSet RepositorySet, policyConfig *policy.PolicyConfig, packages []pkg.PackageInterface, format string, warningOnly bool, filterListProviderSet filterlist.ProviderSet) (int, error) {
	ignoreList := policyConfig.Advisories.IgnoreListForOperation("audit")
	ignoredSeverities := policyConfig.Advisories.IgnoreSeverityForOperation("audit")

	advisoriesAudited := policyConfig.Advisories.Audit != policy.AuditIgnore
	allAdvisories := &Advisories{}
	var unreachableRepos []string
	if advisoriesAudited {
		result, err := a.MatchingAdvisories(repoSet, packages, format == FormatSummary, policyConfig.IgnoreUnreachable.Audit)
		if err != nil {
			return 0, err
		}
		allAdvisories = result.Advisories
		unreachableRepos = result.UnreachableRepos

		// we need the CVE & remote IDs and severity set to filter ignores correctly so if we have any matches using the optimized codepath above
		// and ignores are set then we need to query again the full data to make sure it can be filtered
		if format == FormatSummary && a.NeedsCompleteAdvisoryLoad(allAdvisories, ignoreList, ignoredSeverities) {
			result, err = a.MatchingAdvisories(repoSet, packages, false, policyConfig.IgnoreUnreachable.Audit)
			if err != nil {
				return 0, err
			}
			allAdvisories = result.Advisories
			unreachableRepos = append(unreachableRepos, result.UnreachableRepos...)
		}
	}
	advisories, ignoredAdvisories := a.ProcessAdvisories(allAdvisories, ignoreList, ignoredSeverities)

	abandonedCount := 0
	affectedPackagesCount := advisories.Len()
	failedAdvisoriesCount := 0
	if policyConfig.Advisories.Audit == policy.AuditFail {
		failedAdvisoriesCount = affectedPackagesCount
	}
	var abandonedPackages []pkg.CompletePackageInterface
	if policyConfig.Abandoned.Audit != policy.AuditIgnore {
		// abandonment is per package, so aliases would only report it twice
		canonicalPackages := make([]pkg.PackageInterface, 0, len(packages))
		for _, p := range packages {
			if _, isAlias := p.(pkg.Alias); !isAlias {
				canonicalPackages = append(canonicalPackages, p)
			}
		}
		var err error
		abandonedPackages, err = a.FilterAbandonedPackages(canonicalPackages, policyConfig.Abandoned.FlatIgnoreForOperation("audit"))
		if err != nil {
			return 0, err
		}
		if policyConfig.Abandoned.Audit == policy.AuditFail {
			abandonedCount = len(abandonedPackages)
		}
	}

	var filterAuditor filterlist.FilterListAuditor
	filteredPackages := &repository.NameMap[[]*filterlist.FilterListEntry]{}
	filteredCount := 0
	activeAuditFilterLists := policyConfig.ActiveAuditFilterLists()
	if filterListProviderSet != nil && activeAuditFilterLists.Len() > 0 {
		failingListNames := map[string]bool{}
		for name, list := range activeAuditFilterLists.All() {
			if list.List().Audit == policy.AuditFail {
				failingListNames[name] = true
			}
		}

		filterResult, err := filterAuditor.CollectFilterLists(packages, filterListProviderSet, activeAuditFilterLists.Keys(), policyConfig.IgnoreUnreachable.Audit)
		if err != nil {
			return 0, err
		}
		unreachableRepos = append(unreachableRepos, filterResult.UnreachableRepos...)
		for _, p := range packages {
			entries, err := filterAuditor.GetMatchingAuditEntries(p, filterResult.Filter, policyConfig)
			if err != nil {
				return 0, err
			}
			for _, entry := range entries {
				list, _ := filteredPackages.Get(p.Name())
				// an alias can match the same entry as the package it aliases
				if containsEntry(list, entry) {
					continue
				}
				filteredPackages.Set(p.Name(), append(list, entry))

				if failingListNames[entry.ListName] {
					filteredCount++
				}
			}
		}
	}

	cooldown := policyConfig.Cooldown
	if cooldown == nil {
		cooldown = policy.CooldownPolicyConfigDisabled()
	}
	cooldownPackages := php.NewArray()
	cooldownCount := 0
	if cooldown.Audit != policy.AuditIgnore {
		cooldownPackages = a.cooldownAuditor().Collect(packages, cooldown)
		if cooldown.Audit == policy.AuditFail {
			cooldownCount = cooldownPackages.Len()
		}
	}

	auditResult := StatusOK
	if failedAdvisoriesCount > 0 || abandonedCount > 0 || filteredCount > 0 || cooldownCount > 0 {
		auditResult = StatusFailed
	}

	if format == FormatJSON {
		data := php.NewArray()
		if advisoriesAudited {
			data.Set("advisories", advisoriesArray(advisories))
		}
		if ignoredAdvisories.Len() > 0 {
			data.Set("ignored-advisories", advisoriesArray(ignoredAdvisories))
		}
		if len(unreachableRepos) > 0 {
			data.Set("unreachable-repositories", php.StringList(unreachableRepos))
		}
		abandoned := php.NewArray()
		for _, p := range abandonedPackages {
			abandoned.Set(p.PrettyName(), p.ReplacementPackage().Value())
		}
		data.Set("abandoned", abandoned)
		filter := php.NewArray()
		for name, entries := range filteredPackages.All() {
			list := php.NewArrayCap(len(entries))
			for _, entry := range entries {
				list.Append(php.ArrayOf(
					"packageName", entry.PackageName,
					"listName", entry.ListName,
					"constraint", entry.Constraint.PrettyString(),
					"url", entry.URL.Value(),
					"reason", entry.Reason.Value(),
					"id", entry.ID.Value(),
					"source", entry.Source.Value(),
				))
			}
			filter.Set(name, list)
		}
		data.Set("filter", filter)
		data.Set("cooldown", cooldownPackages)

		encoded, err := json.EncodeDefault(data)
		if err != nil {
			return 0, err
		}
		out.Write(encoded, true, io.Normal)

		return auditResult, nil
	}

	errorOrWarn := "warning"
	if !warningOnly && failedAdvisoriesCount > 0 {
		errorOrWarn = "error"
	}
	if affectedPackagesCount > 0 || ignoredAdvisories.Len() > 0 {
		versions := make(map[string]string, len(packages))
		for _, p := range packages {
			versions[p.Name()] = p.FullPrettyVersion(true, pkg.DisplaySourceRefIfDev)
		}
		passes := []struct {
			advisories *Advisories
			message    string
		}{
			{ignoredAdvisories, "<info>Found %d ignored security vulnerability advisor%s affecting %d package%s%s</info>"},
			{advisories, "<" + errorOrWarn + ">Found %d security vulnerability advisor%s affecting %d package%s%s</" + errorOrWarn + ">"},
		}
		for _, pass := range passes {
			pkgCount, totalAdvisoryCount := countAdvisories(pass.advisories)
			if pkgCount > 0 {
				plurality := "ies"
				if totalAdvisoryCount == 1 {
					plurality = "y"
				}
				pkgPlurality := "s"
				if pkgCount == 1 {
					pkgPlurality = ""
				}
				punctuation := ":"
				if format == FormatSummary {
					punctuation = "."
				}
				out.Write(fmt.Sprintf(pass.message, totalAdvisoryCount, plurality, pkgCount, pkgPlurality, punctuation), true, io.Normal)
				if err := outputAdvisories(out, pass.advisories, versions, format); err != nil {
					return 0, err
				}
			}
		}

		if format == FormatSummary {
			out.Write(`Run "composer audit" for a full list of advisories.`, true, io.Normal)
		}
	} else if advisoriesAudited {
		out.Write("<info>No security vulnerability advisories found.</info>", true, io.Normal)
	}

	if len(unreachableRepos) > 0 {
		out.WriteError("<warning>The following repositories were unreachable:</warning>", true, io.Normal)
		for _, repo := range unreachableRepos {
			out.WriteError("  - "+repo, true, io.Normal)
		}
	}

	if len(abandonedPackages) > 0 && format != FormatSummary {
		if err := outputAbandonedPackages(out, abandonedPackages, format); err != nil {
			return 0, err
		}
	}

	if filteredPackages.Len() > 0 {
		plurality := "s"
		if filteredPackages.Len() == 1 {
			plurality = ""
		}
		punctuation := ":"
		if format == FormatSummary {
			punctuation = "."
		}
		style := "warning"
		if filteredCount > 0 {
			style = "error"
		}

		out.Write(fmt.Sprintf("<%s>Found %d package%s matching filters%s</%s>", style, filteredPackages.Len(), plurality, punctuation, style), true, io.Normal)
		if format != FormatSummary {
			if err := outputFilteredPackages(out, filteredPackages, format); err != nil {
				return 0, err
			}
		}
	}

	if cooldownPackages.Len() > 0 {
		plurality := "s"
		if cooldownPackages.Len() == 1 {
			plurality = ""
		}
		punctuation := ":"
		if format == FormatSummary {
			punctuation = "."
		}
		style := "warning"
		if cooldownCount > 0 {
			style = "error"
		}

		out.Write(fmt.Sprintf("<%s>Found %d package%s still in the cooldown period configured in \"policy.cooldown\"%s</%s>", style, cooldownPackages.Len(), plurality, punctuation, style), true, io.Normal)
		if format != FormatSummary {
			outputCooldownPackages(out, cooldownPackages)
		}
	}

	return auditResult, nil
}

// containsEntry is `in_array($entry, $entries, true)`: the same entry
// object, not an equal one.
func containsEntry(entries []*filterlist.FilterListEntry, entry *filterlist.FilterListEntry) bool {
	return slices.Contains(entries, entry)
}

// outputCooldownPackages ports outputCooldownPackages.
func outputCooldownPackages(out io.IO, cooldownPackages *php.Array) {
	for name, info := range cooldownPackages.All() {
		data, _ := info.(*php.Array)
		if data == nil {
			continue
		}
		prettyVersion, _ := data.Get("prettyVersion")
		releaseDate, _ := data.Get("releaseDate")
		availableIn, _ := data.Get("availableIn")
		source, _ := data.Get("source")

		out.Write(fmt.Sprintf("  - %s (%s) published %s, available in %s", name, php.ToString(prettyVersion), php.ToString(releaseDate), php.ToString(availableIn)), true, io.Normal)
		if php.ToString(source) == "time" {
			out.Write("    The cooldown policy relied on the package-supplied time field because the repository provides no published-time.", true, io.Normal)
		}
	}
}

// advisoriesArray is the JSON form of an advisory map.
func advisoriesArray(advisories *Advisories) *php.Array {
	out := php.NewArrayCap(advisories.Len())
	for name, list := range advisories.All() {
		l := php.NewArrayCap(len(list))
		for _, advisory := range list {
			l.Append(advisory.JSONSerialize())
		}
		out.Set(name, l)
	}

	return out
}

// NeedsCompleteAdvisoryLoad ports needsCompleteAdvisoryLoad: whether
// partial advisories were loaded while severities are ignored or the
// ignore list holds IDs other than Packagist's, which only full
// advisories can be matched against.
func (Auditor) NeedsCompleteAdvisoryLoad(advisories *Advisories, ignoreList, ignoredSeverities *policy.Reasons) bool {
	if advisories.Len() == 0 {
		return false
	}

	// no partial advisories present
	allFull := true
	for _, pkgAdvisories := range advisories.All() {
		for _, advisory := range pkgAdvisories {
			if _, ok := AsSecurityAdvisory(advisory); !ok {
				allFull = false
			}
		}
	}
	if allFull {
		return false
	}

	if ignoredSeverities.Len() > 0 {
		return true
	}

	for _, id := range ignoreList.Keys() {
		if !strings.HasPrefix(id, "PKSA-") {
			return true
		}
	}

	return false
}

// FilterAbandonedPackages ports filterAbandonedPackages: the abandoned
// complete packages whose names ignoreAbandoned (name patterns) does not
// match.
func (Auditor) FilterAbandonedPackages(packages []pkg.PackageInterface, ignoreAbandoned *policy.Reasons) ([]pkg.CompletePackageInterface, error) {
	var filter *php.Regexp
	if ignoreAbandoned.Len() != 0 {
		var err error
		if filter, err = php.Compile(pkg.PackageNamesToRegexp(ignoreAbandoned.Keys(), "{^(?:%s)$}iD")); err != nil {
			return nil, err
		}
	}

	var result []pkg.CompletePackageInterface
	for _, p := range packages {
		complete, ok := p.(pkg.CompletePackageInterface)
		if !ok || !complete.IsAbandoned() {
			continue
		}
		if filter != nil {
			matched, err := filter.IsMatch(p.Name())
			if err != nil {
				return nil, err
			}
			if matched {
				continue
			}
		}
		result = append(result, complete)
	}

	return result, nil
}

// ProcessAdvisories ports processAdvisories: the advisories split into
// the active and the ignored ones. ignoreList holds advisory IDs, remote
// IDs, CVE IDs and package names; ignoredSeverities severity levels; both
// with their reasons.
func (Auditor) ProcessAdvisories(allAdvisories *Advisories, ignoreList, ignoredSeverities *policy.Reasons) (advisories, ignored *Advisories) {
	if ignoreList.Len() == 0 && ignoredSeverities.Len() == 0 {
		return allAdvisories, &Advisories{}
	}

	advisories, ignored = &Advisories{}, &Advisories{}
	var ignoreReason *string
	reasonOf := func(m *policy.Reasons, key string) (*string, bool) {
		reason, ok := m.Get(key)

		return reason, ok
	}

	for packageName, pkgAdvisories := range allAdvisories.All() {
		for _, advisory := range pkgAdvisories {
			isActive := true

			if reason, ok := reasonOf(ignoreList, packageName); ok {
				isActive = false
				ignoreReason = reason
			}

			if reason, ok := reasonOf(ignoreList, advisory.Partial().AdvisoryID); ok {
				isActive = false
				ignoreReason = reason
			}

			security, isSecurity := AsSecurityAdvisory(advisory)
			if isSecurity {
				if security.Severity.Valid {
					if reason, ok := reasonOf(ignoredSeverities, security.Severity.S); ok {
						isActive = false
						if reason == nil {
							reason = new(security.Severity.S + " severity is ignored")
						}
						ignoreReason = reason
					}
				}

				if security.CVE.Valid {
					if reason, ok := reasonOf(ignoreList, security.CVE.S); ok {
						isActive = false
						ignoreReason = reason
					}
				}

				for _, source := range sources(security) {
					s, _ := source.(*php.Array)
					var remoteID any
					if s != nil {
						remoteID, _ = s.Get("remoteId")
					}
					if reason, ok := reasonOf(ignoreList, php.ToString(remoteID)); ok {
						isActive = false
						ignoreReason = reason

						break
					}
				}
			}

			if isActive {
				list, _ := advisories.Get(packageName)
				advisories.Set(packageName, append(list, advisory))

				continue
			}

			// Partial security advisories only used in summary mode
			// and in that case we do not need to cast the object.
			if isSecurity {
				var reason pkg.NullString
				if ignoreReason != nil {
					reason = pkg.Str(*ignoreReason)
				}
				advisory = ToIgnoredAdvisory(security, reason)
			}

			list, _ := ignored.Get(packageName)
			ignored.Set(packageName, append(list, advisory))
		}
	}

	return advisories, ignored
}

// sources returns the advisory's sources as a list.
func sources(advisory *SecurityAdvisory) []any {
	if advisory.Sources == nil {
		return nil
	}

	return advisory.Sources.Values()
}

// countAdvisories ports countAdvisories: the number of affected packages
// and of advisories.
func countAdvisories(advisories *Advisories) (packages, total int) {
	for _, packageAdvisories := range advisories.All() {
		total += len(packageAdvisories)
	}

	return advisories.Len(), total
}

// tableIO is `$io instanceof ConsoleIO`, which the table format needs.
type tableIO interface {
	io.IO
	Table() *console.Table
}

// consoleIO returns out as a ConsoleIO, or the InvalidArgumentException
// the table format raises for other IOs.
func consoleIO(out io.IO) (tableIO, error) {
	if t, ok := out.(tableIO); ok {
		return t, nil
	}

	return nil, &util.InvalidArgumentError{Message: "Cannot use table format with " + out.PHPClass()}
}

func outputAdvisories(out io.IO, advisories *Advisories, versions map[string]string, format string) error {
	switch format {
	case FormatTable:
		t, err := consoleIO(out)
		if err != nil {
			return err
		}

		return outputAdvisoriesTable(t, advisories, versions)
	case FormatPlain:
		return outputAdvisoriesPlain(out, advisories)
	case FormatSummary:
		return nil
	default:
		return &util.InvalidArgumentError{Message: `Invalid format "` + format + `".`}
	}
}

// securityAdvisory is the SecurityAdvisory type check of getSeverity()
// and the other formatting helpers.
func securityAdvisory(advisory Advisory) (*SecurityAdvisory, error) {
	if security, ok := AsSecurityAdvisory(advisory); ok {
		return security, nil
	}

	return nil, &php.EngineError{Class: php.ClassTypeError, Message: `Composer\Advisory\Auditor::getSeverity(): Argument #1 ($advisory) must be of type Composer\Advisory\SecurityAdvisory, Composer\Advisory\PartialSecurityAdvisory given`}
}

// advisoryReport is the decorated table format's report (ui.AdvisoryReport)
// of advisories, with the audited packages' versions.
func advisoryReport(advisories *Advisories, versions map[string]string) (ui.AdvisoryReport, error) {
	report := ui.AdvisoryReport{Width: console.Terminal{}.Width(), Escape: console.Escape}
	for name, packageAdvisories := range advisories.All() {
		p := ui.AdvisoryPackage{Name: name, Version: versions[php.Strtolower(name)]}
		for _, advisory := range packageAdvisories {
			security, err := securityAdvisory(advisory)
			if err != nil {
				return report, err
			}
			a := ui.Advisory{
				Severity:         severity(security),
				ID:               security.AdvisoryID,
				CVE:              "NO CVE",
				Title:            security.Title,
				URL:              security.Link.S,
				AffectedVersions: security.AffectedVersions.PrettyString(),
				ReportedAt:       security.ReportedAt.Format(dumper.RFC3339),
			}
			if strings.HasPrefix(security.AdvisoryID, "PKSA-") {
				a.IDLink = "https://packagist.org/security-advisories/" + security.AdvisoryID
			}
			if security.CVE.Valid {
				a.CVE, a.CVELink = security.CVE.S, "https://www.cve.org/CVERecord?id="+security.CVE.S
			}
			if ignored, ok := advisory.(*IgnoredSecurityAdvisory); ok {
				a.Ignored, a.IgnoreReason = true, ignoreReason(ignored)
			}
			p.Advisories = append(p.Advisories, a)
		}
		report.Packages = append(report.Packages, p)
	}

	return report, nil
}

func outputAdvisoriesTable(out tableIO, advisories *Advisories, versions map[string]string) error {
	if Formats.Surface(FormatTable) == ui.Free && out.IsDecorated() {
		report, err := advisoryReport(advisories, versions)
		if err != nil {
			return err
		}
		out.WriteMessages(report.Markup(), true, io.Normal)

		return nil
	}

	for _, packageAdvisories := range advisories.All() {
		for _, advisory := range packageAdvisories {
			fields := advisoryFields(advisory)
			headers := make([]any, 0, len(fields))
			row := make([]string, 0, len(fields))
			for _, field := range fields {
				headers = append(headers, field.Label)
				row = append(row, field.Value)
			}
			table := out.Table().SetHorizontal(true).SetHeaders(headers)
			if err := table.AddRow(io.SanitizeMessages(row, true)); err != nil {
				return err
			}
			table.SetColumnWidth(1, 80)
			if err := table.SetColumnMaxWidth(1, 80); err != nil {
				return err
			}
			if err := table.Render(); err != nil {
				return err
			}
		}
	}

	return nil
}

func ignoreReason(advisory *IgnoredSecurityAdvisory) string {
	if advisory.IgnoreReason.Valid {
		return advisory.IgnoreReason.S
	}

	return "None specified"
}

// advisoryField is one label => value entry of an advisory's fields.
type advisoryField struct {
	Label string
	Value string
}

// advisoryFields ports getAdvisoryFields: a partial advisory only has the
// fields its repository provided, so the others are left out.
func advisoryFields(advisory Advisory) []advisoryField {
	security, isSecurity := AsSecurityAdvisory(advisory)
	if !isSecurity {
		partial := advisory.Partial()

		return []advisoryField{
			{"Package", partial.PackageName},
			{"Advisory ID", advisoryID(partial)},
			{"Affected versions", partial.AffectedVersions.PrettyString()},
		}
	}

	fields := []advisoryField{
		{"Package", security.PackageName},
		{"Severity", severity(security)},
		{"Advisory ID", advisoryID(&security.PartialSecurityAdvisory)},
		{"CVE", cve(security)},
		{"Title", security.Title},
		{"URL", url(security)},
		{"Affected versions", security.AffectedVersions.PrettyString()},
		{"Reported at", security.ReportedAt.Format(dumper.RFC3339)},
	}
	if ignored, ok := advisory.(*IgnoredSecurityAdvisory); ok {
		fields = append(fields, advisoryField{"Ignore reason", ignoreReason(ignored)})
	}

	return fields
}

func outputAdvisoriesPlain(out io.IO, advisories *Advisories) error {
	var lines []string
	firstAdvisory := true
	for _, packageAdvisories := range advisories.All() {
		for _, advisory := range packageAdvisories {
			if !firstAdvisory {
				lines = append(lines, "--------")
			}
			for _, field := range advisoryFields(advisory) {
				value := field.Value
				if field.Label == "Title" || field.Label == "Affected versions" {
					value = console.Escape(value)
				}
				lines = append(lines, field.Label+": "+value)
			}
			firstAdvisory = false
		}
	}
	out.WriteMessages(lines, true, io.Normal)

	return nil
}

func outputAbandonedPackages(out io.IO, packages []pkg.CompletePackageInterface, format string) error {
	plural := ""
	if len(packages) > 1 {
		plural = "s"
	}
	out.Write(fmt.Sprintf("<error>Found %d abandoned package%s:</error>", len(packages), plural), true, io.Normal)

	if format == FormatPlain {
		for _, p := range packages {
			replacement := "No replacement was suggested"
			if r := p.ReplacementPackage(); r.Valid {
				replacement = "Use " + console.Escape(r.S) + " instead"
			}
			out.Write(fmt.Sprintf("%s is abandoned. %s.", packageNameWithLink(p), replacement), true, io.Normal)
		}

		return nil
	}

	t, err := consoleIO(out)
	if err != nil {
		return err
	}

	table := t.Table().SetHeaders([]any{"Abandoned Package", "Suggested Replacement"}).SetColumnWidth(1, 80)
	if err := table.SetColumnMaxWidth(1, 80); err != nil {
		return err
	}

	for _, p := range packages {
		replacement := "none"
		if r := p.ReplacementPackage(); r.Valid {
			replacement = console.Escape(r.S)
		}
		if err := table.AddRow(io.SanitizeMessages([]string{packageNameWithLink(p), replacement}, true)); err != nil {
			return err
		}
	}

	return table.Render()
}

func packageNameWithLink(p pkg.PackageInterface) string {
	if packageURL := pkg.GetViewSourceOrHomepageURL(p); packageURL.Valid {
		return "<href=" + console.Escape(packageURL.S) + ">" + p.PrettyName() + "</>"
	}

	return p.PrettyName()
}

func severity(advisory *SecurityAdvisory) string {
	return advisory.Severity.S
}

func advisoryID(advisory *PartialSecurityAdvisory) string {
	if strings.HasPrefix(advisory.AdvisoryID, "PKSA-") {
		return "<href=https://packagist.org/security-advisories/" + advisory.AdvisoryID + ">" + advisory.AdvisoryID + "</>"
	}

	return advisory.AdvisoryID
}

func cve(advisory *SecurityAdvisory) string {
	if !advisory.CVE.Valid {
		return "NO CVE"
	}

	return "<href=https://www.cve.org/CVERecord?id=" + advisory.CVE.S + ">" + advisory.CVE.S + "</>"
}

func url(advisory *SecurityAdvisory) string {
	if !advisory.Link.Valid {
		return ""
	}

	return "<href=" + console.Escape(advisory.Link.S) + ">" + console.Escape(advisory.Link.S) + "</>"
}

func outputFilteredPackages(out io.IO, filteredPackages *repository.NameMap[[]*filterlist.FilterListEntry], format string) error {
	if format == FormatPlain {
		for _, data := range filteredPackages.All() {
			for _, entry := range data {
				parts := []string{entry.PackageName + ` matched dependency policy "` + entry.ListName + `"`}
				if entry.Reason.Valid {
					parts = append(parts, "Reason: "+entry.Reason.S)
				}
				if entry.URL.Valid {
					parts = append(parts, "URL: "+entry.URL.S)
				}
				if entry.Source.Valid {
					parts = append(parts, "Source: "+entry.Source.S)
				}
				out.Write(strings.Join(parts, ". ")+".", true, io.Normal)
			}
		}

		return nil
	}

	t, err := consoleIO(out)
	if err != nil {
		return err
	}

	table := t.Table().SetHeaders([]any{"Package", "Versions", "List", "URL", "Reason", "ID", "Source"})
	if err := table.SetColumnMaxWidth(4, 40); err != nil {
		return err
	}

	for _, data := range filteredPackages.All() {
		for _, entry := range data {
			if err := table.AddRow(io.SanitizeMessages([]string{
				entry.PackageName,
				entry.Constraint.PrettyString(),
				entry.ListName,
				entry.URL.S,
				entry.Reason.S,
				entry.ID.S,
				entry.Source.S,
			}, true)); err != nil {
				return err
			}
		}
	}

	return table.Render()
}
