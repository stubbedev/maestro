// Ports src/Composer/Package/Loader/RootPackageLoader.php.

package loader

import (
	"errors"
	"strings"

	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/semver"
	"github.com/stubbedev/maestro/internal/util"
)

// RootConfig is the part of Composer\Config RootPackageLoader uses.
type RootConfig interface {
	// Repositories ports Config::getRepositories.
	Repositories() *php.Array
}

// RepositoryManager is the part of Composer\Repository\RepositoryManager
// (with RepositoryFactory) RootPackageLoader uses.
type RepositoryManager interface {
	// AddDefaultRepositories adds each of
	// RepositoryFactory::defaultRepos(null, $config, $manager) to the
	// manager, telling each VcsRepository among them (also behind a
	// FilterRepository) the branches the root package requires
	// (VcsRepository::setRootRequiredBranches): normalized branch
	// versions by lowercased package name.
	AddDefaultRepositories(rootRequiredBranches map[string][]string) error
}

// VersionData is the array VersionGuesser::guessVersion returns.
type VersionData struct {
	Version              string
	PrettyVersion        string
	Commit               pkg.NullString
	FeatureVersion       pkg.NullString
	FeaturePrettyVersion pkg.NullString
}

// VersionGuesser is the part of Composer\Package\Version\VersionGuesser
// RootPackageLoader uses; pkg/version implements it.
type VersionGuesser interface {
	// GuessVersion ports guessVersion; nil is null.
	GuessVersion(packageConfig *php.Array, path string) (*VersionData, error)
	// RootVersionFromEnv ports getRootVersionFromEnv.
	RootVersionFromEnv() (string, error)
}

// RootPackageLoader ports Composer\Package\Loader\RootPackageLoader: it
// loads the root package from composer.json, guessing its version and
// collecting aliases, stability flags and references from its requires.
type RootPackageLoader struct {
	*ArrayLoader

	manager        RepositoryManager
	config         RootConfig
	versionGuesser VersionGuesser
	io             io.IO
}

// NewRootPackageLoader ports RootPackageLoader::__construct. PHP builds a
// VersionGuesser when none is given; here versionGuesser is required.
// parser and io may be nil.
func NewRootPackageLoader(manager RepositoryManager, config RootConfig, parser *pkg.VersionParser, versionGuesser VersionGuesser, io io.IO) *RootPackageLoader {
	return &RootPackageLoader{
		ArrayLoader:    NewArrayLoader(parser, false),
		manager:        manager,
		config:         config,
		versionGuesser: versionGuesser,
		io:             io,
	}
}

// Load ports RootPackageLoader::load with the current directory.
func (l *RootPackageLoader) Load(config *php.Array, class string) (pkg.PackageInterface, error) {
	cwd, err := util.GetCwd(true)
	if err != nil {
		return nil, err
	}

	return l.LoadIn(config, class, cwd)
}

// LoadIn ports RootPackageLoader::load: the root package of config, whose
// version is guessed from the VCS checkout in cwd when config has none.
func (l *RootPackageLoader) LoadIn(config *php.Array, class, cwd string) (pkg.PackageInterface, error) {
	config = config.Clone()

	if !config.Isset("name") {
		config.Set("name", "__root__")
	} else {
		name, ok := config.At("name").(string)
		if !ok {
			return nil, pkg.ArgumentTypeError(`Composer\Package\Loader\ValidatingArrayLoader::hasPackageNamingError`, 1, "name", "string", config.At("name"))
		}

		if msg, bad, err := HasPackageNamingError(name, false); err != nil {
			return nil, err
		} else if bad {
			return nil, &util.RuntimeError{Message: "Your package name " + msg}
		}
	}

	autoVersioned, err := l.setVersion(config, cwd)
	if err != nil {
		return nil, err
	}

	p, err := l.ArrayLoader.Load(config, class)
	if err != nil {
		return nil, err
	}

	var realPackage *pkg.RootPackage

	switch p := p.(type) {
	case *pkg.RootAliasPackage:
		realPackage, _ = p.AliasOf().(*pkg.RootPackage)
	case *pkg.RootPackage:
		realPackage = p
	}

	if realPackage == nil {
		return nil, &util.LogicError{Message: `Expecting a Composer\Package\RootPackage at this point`}
	}

	if autoVersioned {
		realPackage.ReplaceVersion(realPackage.Version(), pkg.DefaultPrettyVersion)
	}

	if ms := config.At("minimum-stability"); ms != nil {
		// normalizeStability($stability) is untyped (composer/semver
		// declares no strict_types) and starts with (string) $stability:
		// a scalar is cast, an array is PHP's "Array to string
		// conversion" warning, which Composer's ErrorHandler throws
		if _, ok := ms.(*php.Array); ok {
			err := &util.ErrorException{Message: "Array to string conversion"}

			return nil, err
		}

		normalized, err := semver.NormalizeStability(php.ToString(ms))
		if err != nil {
			return nil, err
		}

		realPackage.SetMinimumStability(normalized)
	}

	requiredBranches, err := l.setRequireData(config, realPackage)
	if err != nil {
		return nil, err
	}

	if pv := config.At("prefer-stable"); pv != nil {
		realPackage.SetPreferStable(php.ToBool(pv))
	}

	if c := config.At("config"); c != nil {
		a, err := arrayArg(`Composer\Package\RootPackage::setConfig`, "config", "array", c)
		if err != nil {
			return nil, err
		}

		realPackage.SetConfig(a)
	}

	if err := l.manager.AddDefaultRepositories(requiredBranches); err != nil {
		return nil, err
	}

	realPackage.SetRepositories(l.config.Repositories())

	return p, nil
}

// setVersion fills in the version when config has none, reporting whether
// it fell back to 1.0.0.
func (l *RootPackageLoader) setVersion(config *php.Array, cwd string) (bool, error) {
	if config.Isset("version") {
		return false, nil
	}

	var commit pkg.NullString

	// override with env var if available
	if env, _ := util.GetEnv("COMPOSER_ROOT_VERSION"); php.ToBool(env) {
		version, err := l.versionGuesser.RootVersionFromEnv()
		if err != nil {
			return false, err
		}

		config.Set("version", version)
	} else {
		versionData, err := l.versionGuesser.GuessVersion(config, cwd)
		if err != nil {
			return false, err
		}

		if versionData != nil {
			config.Set("version", versionData.PrettyVersion)
			config.Set("version_normalized", versionData.Version)
			commit = versionData.Commit
		}
	}

	autoVersioned := false

	if !config.Isset("version") {
		name, _ := config.At("name").(string)
		typ, _ := config.At("type").(string)

		if l.io != nil && name != "__root__" && typ != "project" {
			l.io.Warning("Composer could not detect the root package ("+name+") version, defaulting to '1.0.0'. See https://getcomposer.org/root-version", nil)
		}

		config.Set("version", "1.0.0")

		autoVersioned = true
	}

	if php.ToBool(commit.Value()) {
		config.Set("source", php.ArrayOf("type", "", "url", "", "reference", commit.S))
		config.Set("dist", php.ArrayOf("type", "", "url", "", "reference", commit.S))
	}

	return autoVersioned, nil
}

// setRequireData sets the aliases, stability flags and references taken
// from the root requirements, and checks the link names; it returns the
// branches the root requirements name.
func (l *RootPackageLoader) setRequireData(config *php.Array, realPackage *pkg.RootPackage) (map[string][]string, error) {
	aliases := php.NewArray()
	stabilityFlags := php.NewArray()
	references := php.NewArray()
	requiredBranches := map[string][]string{}

	for _, linkType := range [...]string{"require", "require-dev"} {
		if !config.Isset(linkType) {
			continue
		}

		t, _ := pkg.SupportedLinkType(linkType)
		links := php.NewArray()

		for link := range pkg.LinksByMethod(realPackage, t.Method).Values() {
			links.Set(link.Target(), link.Constraint().PrettyString())
		}

		var err error
		if aliases, err = l.extractAliases(links, aliases); err != nil {
			return nil, err
		}

		if stabilityFlags, err = ExtractStabilityFlags(links, realPackage.MinimumStability(), stabilityFlags); err != nil {
			return nil, err
		}

		if references, err = ExtractReferences(links, references); err != nil {
			return nil, err
		}

		if err = l.extractRequiredBranches(links, requiredBranches); err != nil {
			return nil, err
		}

		if name := config.At("name"); links.Has(name) {
			return nil, &util.RuntimeError{Message: "Root package '" + php.ToString(name) + "' cannot require itself in its composer.json" + php.EOL +
				"Did you accidentally name your root package after an external package?"}
		}
	}

	for _, t := range pkg.SupportedLinkTypes() {
		links := config.ArrayAt(t.Type)
		if links == nil {
			continue
		}

		for k := range links.All() {
			if k.IsInt() {
				return nil, pkg.ArgumentTypeError(`Composer\Package\Loader\ValidatingArrayLoader::hasPackageNamingError`, 1, "name", "string", k.Value())
			}

			if msg, bad, err := HasPackageNamingError(k.String(), true); err != nil {
				return nil, err
			} else if bad {
				return nil, &util.RuntimeError{Message: t.Type + "." + msg}
			}
		}
	}

	realPackage.SetAliases(aliases)
	realPackage.SetStabilityFlags(stabilityFlags)
	realPackage.SetReferences(references)

	return requiredBranches, nil
}

var (
	inlineAlias          = php.MustCompile(`{(?:^|\| *|, *)([^,\s#|]+)(?:#[^ ]+)? +as +([^,\s|]+)(?:$| *\|| *,)}`)
	orSplit              = php.MustCompile(`{\s*\|\|?\s*}`)
	andSplit             = php.MustCompile(`{(?<!^|as|[=>< ,]) *(?<!-)[, ](?!-) *(?!,|as|$)}`)
	explicitStability    = php.MustCompile(`{^[^@]*?@(stable|RC|beta|alpha|dev)$}i`)
	stripInlineAlias     = php.MustCompile(`{^([^,\s@]+) as .+$}`)
	singleVersion        = php.MustCompile(`{^[^,\s@]+$}`)
	referenceInConstrant = php.MustCompile(`{^[^,\s@]+?#([a-f0-9]+)$}`)
	inlineAliasTarget    = php.MustCompile(`{ +as +[^,\s|]+}`)
	constraintSplit      = php.MustCompile(`{\s*(?:\|\|?|,)\s*|\s+}`)
	referenceOrFlag      = php.MustCompile(`{[#@].*$}`)
	alphanumericStart    = php.MustCompile(`{^[a-z0-9]}i`)
)

// extractRequiredBranches ports RootPackageLoader::extractRequiredBranches:
// adds the normalized dev versions requires (name => constraint) name to
// branches, by lowercased package name.
func (l *RootPackageLoader) extractRequiredBranches(requires *php.Array, branches map[string][]string) error {
	for k, v := range requires.All() {
		reqVersion, _, err := inlineAliasTarget.Replace(php.ToString(v), "", -1)
		if err != nil {
			return err
		}

		constraints, err := constraintSplit.Split(php.Trim(reqVersion), -1, 0)
		if err != nil {
			return err
		}

		for _, constraint := range constraints {
			if constraint, _, err = referenceOrFlag.Replace(constraint, "", -1); err != nil {
				return err
			}

			startsAlphanumeric, err := alphanumericStart.IsMatch(constraint)
			if err != nil {
				return err
			}
			if !startsAlphanumeric || semver.ParseStability(constraint) != semver.StabilityDev {
				continue
			}

			normalized, err := l.VersionParser().Normalize(constraint)
			if unexpected := (*semver.UnexpectedValueError)(nil); errors.As(err, &unexpected) {
				continue
			}
			if err != nil {
				return err
			}

			name := php.Strtolower(k.String())
			branches[name] = append(branches[name], normalized)
		}
	}

	return nil
}

// extractAliases ports RootPackageLoader::extractAliases: the inline
// aliases ("1.0.x-dev as 1.2.0") of requires (name => constraint),
// appended to aliases.
func (l *RootPackageLoader) extractAliases(requires, aliases *php.Array) (*php.Array, error) {
	for k, v := range requires.All() {
		reqName := k.String()
		reqVersion := php.ToString(v)

		match, err := inlineAlias.MatchStrictGroups(reqVersion)
		if err != nil {
			return nil, err
		}

		if match != nil {
			version, err := l.versionParser.NormalizeWithFullVersion(match.Get(1), reqVersion)
			if err != nil {
				return nil, err
			}

			aliasNormalized, err := l.versionParser.NormalizeWithFullVersion(match.Get(2), reqVersion)
			if err != nil {
				return nil, err
			}

			aliases.Append(php.ArrayOf(
				"package", php.Strtolower(reqName),
				"version", version,
				"alias", match.Get(2),
				"alias_normalized", aliasNormalized,
			))
		} else if strings.Contains(reqVersion, " as ") {
			return nil, &util.UnexpectedValueError{Message: "Invalid alias definition in \"" + reqName + "\": \"" + reqVersion +
				"\". Aliases should be in the form \"exact-version as other-exact-version\"."}
		}
	}

	return aliases, nil
}

// ExtractStabilityFlags ports RootPackageLoader::extractStabilityFlags:
// the stability flags (name => BasePackage::STABILITY_*) of requires
// (name => constraint), from explicit @flags or unstable versions, merged
// into a copy of stabilityFlags.
func ExtractStabilityFlags(requires *php.Array, minimumStability string, stabilityFlags *php.Array) (*php.Array, error) {
	stabilityFlags = stabilityFlags.Clone()
	minimum, hasMinimum := pkg.StabilityValue(minimumStability)

	flagAbove := func(name string, stability int) bool {
		v, ok := stabilityFlags.Get(name)

		return ok && v != nil && php.ToInt(v) > int64(stability)
	}

	for k, v := range requires.All() {
		reqName := k.String()

		// extract all sub-constraints in case it is an OR/AND multi-constraint
		var constraints []string

		orParts, err := orSplit.Split(php.Trim(php.ToString(v)), -1, 0)
		if err != nil {
			return nil, err
		}

		for _, orConstraint := range orParts {
			andParts, err := andSplit.Split(orConstraint, -1, 0)
			if err != nil {
				return nil, err
			}

			constraints = append(constraints, andParts...)
		}

		// parse explicit stability flags to the most unstable
		matched := false

		for _, constraint := range constraints {
			match, err := explicitStability.MatchStrictGroups(constraint)
			if err != nil {
				return nil, err
			}

			if match == nil {
				continue
			}

			name := php.Strtolower(reqName)
			normalized, err := semver.NormalizeStability(match.Get(1))
			if err != nil {
				return nil, err
			}

			stability, _ := pkg.StabilityValue(normalized)

			if flagAbove(name, stability) {
				continue
			}

			stabilityFlags.Set(name, stability)

			matched = true
		}

		if matched {
			continue
		}

		for _, constraint := range constraints {
			// infer flags for requirements that have an explicit -dev or -beta version specified but only
			// for those that are more unstable than the minimumStability or existing flags
			// Both patterns backtrack over a long constraint (".+$" before a
			// newline, a class run before "$"), and Preg::* throws.
			reqVersion, _, err := stripInlineAlias.Replace(constraint, "$1", -1)
			if err != nil {
				return nil, err
			}
			if ok, err := singleVersion.IsMatch(reqVersion); err != nil {
				return nil, err
			} else if !ok {
				continue
			}

			stabilityName := semver.ParseStability(reqVersion)
			if stabilityName == semver.StabilityStable {
				continue
			}

			name := php.Strtolower(reqName)
			stability, _ := pkg.StabilityValue(stabilityName)

			if flagAbove(name, stability) || (hasMinimum && minimum > stability) {
				continue
			}

			stabilityFlags.Set(name, stability)
		}
	}

	return stabilityFlags, nil
}

// ExtractReferences ports RootPackageLoader::extractReferences: the
// commit references ("dev-main#abc123") of requires (name => constraint),
// merged into a copy of references.
func ExtractReferences(requires, references *php.Array) (*php.Array, error) {
	references = references.Clone()

	for k, v := range requires.All() {
		reqVersion, _, err := stripInlineAlias.Replace(php.ToString(v), "$1", -1)
		if err != nil {
			return nil, err
		}

		match, err := referenceInConstrant.MatchStrictGroups(reqVersion)
		if err != nil {
			return nil, err
		}

		if match != nil && semver.ParseStability(reqVersion) == semver.StabilityDev {
			references.Set(php.Strtolower(k.String()), match.Get(1))
		}
	}

	return references, nil
}
