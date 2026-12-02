// Ports ShowCommand::findLatestPackage of src/Composer/Command/ShowCommand.php,
// shared by show --latest (outdated) and raise.

package command

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stubbedev/maestro/internal/cache"
	"github.com/stubbedev/maestro/internal/composer"
	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/pkg/version"
	"github.com/stubbedev/maestro/internal/policy"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/semver"
)

var (
	showMajorPattern = php.MustCompile(`{^(?P<zero_major>(?:0\.)+)?(?P<first_meaningful>\d+)\.}`)
	showTrailingZero = php.MustCompile(`{(\.0)+$}D`)
)

// latestRepositorySet is the repository set latest versions are looked up
// in: every repository, with the root package's stability settings.
func latestRepositorySet(comp *composer.Composer) (*repository.RepositorySet, error) {
	set, err := repository.NewRepositorySet(comp.Package().MinimumStability(), comp.Package().StabilityFlags(), nil, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	composite, err := repository.NewCompositeRepository(comp.RepositoryManager().Repositories())
	if err != nil {
		return nil, err
	}
	if err := set.AddRepository(composite); err != nil {
		return nil, err
	}

	return set, nil
}

// preloadLatest loads the metadata of the named packages in parallel
// upfront, so that the lookups of their latest versions hit the fresh
// cache; without a usable cache it does nothing.
func preloadLatest(comp *composer.Composer, set *repository.RepositorySet, names []string) error {
	repoDir, err := comp.Config().Get("cache-repo-dir", 0)
	if err != nil {
		return err
	}
	if !cache.IsUsable(php.ToString(repoDir)) {
		return nil
	}

	return set.PreloadPackages(names)
}

// withheldRelease is a newer release than the newest installable version
// that is still in the cooldown period.
type withheldRelease struct {
	pkg         pkg.PackageInterface
	releaseDate time.Time
	availableIn string
}

// latestFound is findLatestPackage's result: the latest package matching
// the installed one, and the release still in the cooldown period that
// becomes installable first.
type latestFound struct {
	latest   pkg.PackageInterface
	withheld *withheldRelease
}

// latestFinder looks up the latest version of installed packages:
// ShowCommand::findLatestPackage's repository set, platform, platform
// requirement filter and cooldown policy (nil for none).
type latestFinder struct {
	io                io.IO
	comp              *composer.Composer
	repositorySet     *repository.RepositorySet
	platformRepo      *repository.PlatformRepository
	platformReqFilter version.PlatformRequirementFilter
	cooldown          *policy.CooldownPolicyConfig
	// exclude leaves out candidate versions (FindBestCandidateOptions.Exclude).
	exclude func(p pkg.PackageInterface) bool
}

// find ports ShowCommand::findLatestPackage.
func (f latestFinder) find(p pkg.PackageInterface, majorOnly, minorOnly, patchOnly bool) (latestFound, error) {
	// find the latest version allowed in this repo set
	name := p.Name()
	platformPackages, err := f.platformRepo.Packages()
	if err != nil {
		return latestFound{}, err
	}
	var selectorCooldown []version.Cooldown
	if f.cooldown != nil {
		selectorCooldown = append(selectorCooldown, f.cooldown)
	}
	versionSelector := version.NewVersionSelector(f.repositorySet, platformPackages, selectorCooldown...)
	stability := f.comp.Package().MinimumStability()
	flags := f.comp.Package().StabilityFlags()
	if flag, ok := flags.Get(name); ok {
		stability = ""
		for k, v := range pkg.Stabilities().All() {
			if php.StrictEquals(v, flag) {
				stability = k.String()

				break
			}
		}
	}

	bestStability := stability
	if f.comp.Package().PreferStable() {
		bestStability = p.Stability()
	}

	targetVersion := ""
	if strings.HasPrefix(p.Version(), "dev-") {
		targetVersion = p.Version()

		// dev-x branches are considered to be on the latest major version always, do not look up for a new commit as that is deemed a minor upgrade (albeit risky)
		if majorOnly {
			return latestFound{}, nil
		}
	}

	if targetVersion == "" {
		if majorOnly {
			m, err := showMajorPattern.Match(p.Version())
			if err != nil {
				return latestFound{}, err
			}
			if m != nil {
				fm, _ := m.Named("first_meaningful")
				zm, _ := m.Named("zero_major")
				firstMeaningful, _ := strconv.Atoi(fm)
				targetVersion = ">=" + zm + strconv.Itoa(firstMeaningful+1) + ",<9999999-dev"
			}
		}

		if minorOnly {
			targetVersion = "^" + p.Version()
		}

		if patchOnly {
			trimmedVersion, _, err := showTrailingZero.Replace(p.Version(), "", -1)
			if err != nil {
				return latestFound{}, err
			}
			partsNeeded := 3
			if strings.HasPrefix(trimmedVersion, "0") {
				partsNeeded = 4
			}
			for strings.Count(trimmedVersion, ".")+1 < partsNeeded {
				trimmedVersion += ".0"
			}
			targetVersion = "~" + trimmedVersion
		}
	}

	var showWarnings func(pkg.PackageInterface) bool
	if !f.io.IsVerbose() {
		showWarnings = func(candidate pkg.PackageInterface) bool {
			if strings.HasPrefix(candidate.Version(), "dev-") || strings.HasPrefix(p.Version(), "dev-") {
				return false
			}

			return semver.VersionCompare(candidate.Version(), p.Version()) <= 0
		}
	}
	candidate, err := versionSelector.FindBestCandidate(name, version.FindBestCandidateOptions{
		TargetPackageVersion:      targetVersion,
		PreferredStability:        bestStability,
		PlatformRequirementFilter: f.platformReqFilter,
		IO:                        f.io,
		ShowWarnings:              showWarnings,
		Exclude:                   f.exclude,
	})
	if err != nil {
		return latestFound{}, err
	}
	for {
		alias, ok := candidate.(pkg.Alias)
		if !ok {
			break
		}
		candidate = alias.AliasOf()
	}

	latest := candidate
	// versions exist but none is installable on this platform, so there is nothing to update to
	if latest == nil && len(versionSelector.PlatformRejectedCandidates()) > 0 {
		latest = p
	}

	var withheld *withheldRelease
	if f.cooldown != nil && !strings.HasPrefix(p.Version(), "dev-") {
		// with prefer-stable, a less stable version is only selected when every stable one in range
		// was withheld or rejected
		isStabilityFallback := latest != nil && f.comp.Package().PreferStable() && latest.StabilityPriority() > p.StabilityPriority()
		withheldCandidates := slices.Clone(versionSelector.WithheldCandidates())
		installedIsWithheld := false
		for i := range withheldCandidates {
			for {
				alias, ok := withheldCandidates[i].Package.(pkg.Alias)
				if !ok {
					break
				}
				withheldCandidates[i].Package = alias.AliasOf()
			}
			if withheldCandidates[i].Package.Version() == p.Version() {
				installedIsWithheld = true
			}
		}

		// the installed version is itself still in the f.cooldown period, e.g. the period was configured after
		// installing it, so the older releases the selector fell back to are no update either
		if installedIsWithheld && (latest == nil || isStabilityFallback || semver.VersionCompare(latest.Version(), p.Version()) < 0) {
			latest = p
		}

		// a waiting release is only worth mentioning if it is newer than what can be installed already
		baseline := p
		if latest != nil && semver.VersionCompare(latest.Version(), p.Version()) > 0 {
			baseline = latest
		}
		var found *withheldRelease
		for _, withheldCandidate := range withheldCandidates {
			// the first release to clear the f.cooldown period among those newer than the baseline,
			// a withheld backport to an older branch is no update
			if semver.VersionCompare(withheldCandidate.Package.Version(), baseline.Version()) <= 0 {
				continue
			}
			if found == nil || withheldCandidate.ReleaseDate.Before(found.releaseDate) {
				found = &withheldRelease{pkg: withheldCandidate.Package, releaseDate: withheldCandidate.ReleaseDate}
			}
		}

		if found != nil {
			found.availableIn = f.cooldown.FormatTimeUntilAvailable(found.releaseDate, time.Now(), false)
			withheld = found
		}
	}

	return latestFound{latest: latest, withheld: withheld}, nil
}
