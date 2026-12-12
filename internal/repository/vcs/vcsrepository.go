// Ports src/Composer/Repository/VcsRepository.php.

package vcs

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/phperr"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/pkg/loader"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/semver"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/http"
	uvcs "github.com/stubbedev/maestro/internal/util/vcs"
)

// VcsRepositoryClass is the PHP class of VcsRepository, which the Svn and
// Perforce downloaders test packages' repositories against.
const VcsRepositoryClass = `Composer\Repository\VcsRepository`

// TransportErrors are VcsRepository's $versionTransportExceptions: the
// TransportExceptions that made tags and branches be skipped, by name.
type TransportErrors struct {
	Tags     *repository.NameMap[*util.TransportError]
	Branches *repository.NameMap[*util.TransportError]
}

// Options are the optional arguments of VcsRepository's constructor.
type Options struct {
	// Drivers are $drivers: nil is DefaultDrivers().
	Drivers []NamedDriver
	// VersionCache is $versionCache: nil for none.
	VersionCache repository.VersionCache
}

// VcsRepository ports Composer\Repository\VcsRepository: the packages of
// the tags and branches of a VCS repository, read by the driver that
// handles its url when first used.
type VcsRepository struct {
	repository.ArrayRepository

	url                        string
	packageName                string
	isVerbose                  bool
	isVeryVerbose              bool
	io                         io.IO
	config                     http.Config
	versionParser              *pkg.VersionParser
	typ                        string
	loader                     loader.LoaderInterface
	repoConfig                 *php.Array
	httpDownloader             http.Getter
	processExecutor            uvcs.Process
	branchErrorOccurred        bool
	drivers                    []NamedDriver
	driver                     Driver
	versionCache               repository.VersionCache
	emptyReferences            []string
	versionTransportExceptions TransportErrors
	// onlyBranchesRegex and excludeBranchesRegex are the patterns of the
	// "only-branches" and "exclude-branches" repo config; nil without one.
	onlyBranchesRegex    *php.Regexp
	excludeBranchesRegex *php.Regexp
	// rootRequiredBranches are the normalized branch versions the root
	// package requires, by lowercased package name: they bypass
	// "only-branches".
	rootRequiredBranches map[string][]string

	// defaultDrivers tells whether drivers are DefaultDrivers().
	defaultDrivers bool
	// scan is the outcome of initialize's reading of the repository,
	// nil until it completed with the default loader; inherited is the
	// scan of a repository of the same configuration this one loads its
	// packages from instead (InheritState).
	scan, inherited *vcsScan
	// loading is the package data the scan in progress loaded.
	loading []*php.Array
}

// vcsScan is what initialize read of a repository: the data it loaded
// packages from, in order, and what else it learnt.
type vcsScan struct {
	driver                     Driver
	packageName                string
	packages                   []*php.Array
	branchErrorOccurred        bool
	emptyReferences            []string
	versionTransportExceptions TransportErrors
	rootRequiredBranches       map[string][]string
}

var (
	_ repository.RepositoryInterface    = (*VcsRepository)(nil)
	_ repository.ConfigurableRepository = (*VcsRepository)(nil)
)

// NewVcsRepository is new VcsRepository($repoConfig, $io, $config,
// $httpDownloader, $dispatcher, $process, $drivers, $versionCache). A nil
// process is a new ProcessExecutor; httpDownloader may be nil for
// repositories whose driver does not use the API.
func NewVcsRepository(repoConfig *php.Array, ioi io.IO, config http.Config, httpDownloader http.Getter, process uvcs.Process, opts Options) (*VcsRepository, error) {
	r := &VcsRepository{
		drivers:      opts.Drivers,
		versionCache: opts.VersionCache,
		versionTransportExceptions: TransportErrors{
			Tags:     &repository.NameMap[*util.TransportError]{},
			Branches: &repository.NameMap[*util.TransportError]{},
		},
	}
	r.Extend(r, r.initialize)

	if len(r.drivers) == 0 {
		r.drivers = DefaultDrivers()
		r.defaultDrivers = true
	}

	repoConfig = repoConfig.Clone()

	url, err := util.ExpandPath(pathString(repoConfig, "url"))
	if err != nil {
		return nil, err
	}

	repoConfig.Set("url", url)
	r.url = url
	r.io = ioi

	r.typ = "vcs"
	if v, _ := repoConfig.Get("type"); v != nil {
		r.typ = php.ToString(v)
	}

	r.isVerbose = ioi.IsVerbose()
	r.isVeryVerbose = ioi.IsVeryVerbose()
	r.config = config
	r.repoConfig = repoConfig
	r.httpDownloader = httpDownloader

	r.processExecutor = process
	if r.processExecutor == nil {
		r.processExecutor = http.NewProcessExecutor(ioi)
	}

	if r.onlyBranchesRegex, err = r.createBranchFilterRegex("only-branches"); err != nil {
		return nil, err
	}
	if r.excludeBranchesRegex, err = r.createBranchFilterRegex("exclude-branches"); err != nil {
		return nil, err
	}

	return r, nil
}

// NewRepository is the repository.Constructor of the "vcs" type and its
// aliases (git, github, gitlab, ...), for RepositoryManager's registry.
func NewRepository(config *php.Array, deps repository.Deps) (repository.RepositoryInterface, error) {
	var (
		httpDownloader http.Getter
		process        uvcs.Process
	)

	if deps.HTTPDownloader != nil {
		httpDownloader = deps.HTTPDownloader
	}

	if deps.Process != nil {
		process = deps.Process
	}

	return NewVcsRepository(config, deps.IO, deps.Config.ForHTTP(), httpDownloader, process, Options{})
}

// PHPClass returns the PHP class name.
func (r *VcsRepository) PHPClass() string { return VcsRepositoryClass }

// SetRootRequiredBranches ports setRootRequiredBranches: the normalized
// branch versions the root package requires, by lowercased package name.
func (r *VcsRepository) SetRootRequiredBranches(branches map[string][]string) {
	r.rootRequiredBranches = branches
}

// RepoName ports VcsRepository::getRepoName. When no driver can be set
// up, where PHP throws, the configured type names the driver.
func (r *VcsRepository) RepoName() string {
	driverType := r.typ

	if driver, err := r.Driver(); err == nil && driver != nil {
		driverType = driver.PHPClass()

		for _, d := range r.drivers {
			if d.Type.Class == driverType {
				driverType = d.Name

				break
			}
		}
	}

	return "vcs repo (" + driverType + " " + util.SanitizeURL(r.url) + ")"
}

// RepoConfig ports getRepoConfig.
func (r *VcsRepository) RepoConfig() *php.Array { return r.repoConfig }

// SetLoader ports setLoader.
func (r *VcsRepository) SetLoader(l loader.LoaderInterface) { r.loader = l }

// driverDeps are the collaborators handed to the drivers.
func (r *VcsRepository) driverDeps() Deps {
	return Deps{IO: r.io, Config: r.config, HTTPDownloader: r.httpDownloader, Process: r.processExecutor}
}

// Driver ports getDriver: the driver of the repository, initialized; nil
// when no driver supports its url.
func (r *VcsRepository) Driver() (Driver, error) {
	if r.driver != nil {
		return r.driver, nil
	}

	deps := r.driverDeps()

	for _, d := range r.drivers {
		if d.Name == r.typ {
			return r.setDriver(d.Type, deps)
		}
	}

	for _, deep := range []bool{false, true} {
		for _, d := range r.drivers {
			ok, err := d.Type.Supports(deps, r.url, deep)
			if err != nil {
				return nil, err
			}

			if ok {
				return r.setDriver(d.Type, deps)
			}
		}
	}

	return nil, nil
}

// setDriver creates and initializes the driver of typ. As in PHP, the
// driver is kept when its initialization fails.
func (r *VcsRepository) setDriver(typ DriverType, deps Deps) (Driver, error) {
	r.driver = typ.New(r.repoConfig, deps)

	if err := r.driver.Initialize(); err != nil {
		return nil, err
	}

	return r.driver, nil
}

// HadInvalidBranches ports hadInvalidBranches.
func (r *VcsRepository) HadInvalidBranches() bool { return r.branchErrorOccurred }

// EmptyReferences ports getEmptyReferences: the identifiers found to have
// no composer.json.
func (r *VcsRepository) EmptyReferences() []string { return r.emptyReferences }

// VersionTransportExceptions ports getVersionTransportExceptions.
func (r *VcsRepository) VersionTransportExceptions() TransportErrors {
	return r.versionTransportExceptions
}

// label is the name of the package in messages.
func (r *VcsRepository) label() string {
	if r.packageName != "" {
		return r.packageName
	}

	return util.SanitizeURL(r.url)
}

// writeVerbose writes msg at -vv, or overwrites the current line with it
// at -v.
func (r *VcsRepository) writeVerbose(msg string) {
	if r.isVeryVerbose {
		r.io.WriteError(msg, true, io.Normal)
	} else if r.isVerbose {
		r.io.OverwriteError(msg, false, -1, io.Normal)
	}
}

// writeVeryVerbose writes msg at -vv.
func (r *VcsRepository) writeVeryVerbose(msg string) {
	if r.isVeryVerbose {
		r.io.WriteError(msg, true, io.Normal)
	}
}

// initialize ports VcsRepository::initialize: the packages of every tag
// and branch.
func (r *VcsRepository) initialize() error {
	r.InitializeBase()
	if r.inherited != nil && r.loader == nil && maps.EqualFunc(r.inherited.rootRequiredBranches, r.rootRequiredBranches, slices.Equal) {
		return r.loadScan(r.inherited)
	}
	defaultLoader := r.loader == nil

	driver, err := r.Driver()
	if err != nil {
		return err
	}

	if driver == nil {
		return &util.InvalidArgumentError{Message: "No driver found to handle VCS repository " + util.SanitizeURL(r.url)}
	}

	r.versionParser = pkg.NewVersionParser()
	if r.loader == nil {
		r.loader = loader.NewArrayLoader(r.versionParser, false)
	}
	r.loading = nil

	hasRootIdentifierComposerJSON, err := r.readRootComposerJSON(driver)
	if err != nil {
		return err
	}

	if err := r.loadTags(driver); err != nil {
		return err
	}

	if !r.isVeryVerbose {
		r.io.OverwriteError("", false, -1, io.Normal)
	}

	if err := r.loadBranches(driver, hasRootIdentifierComposerJSON); err != nil {
		return err
	}

	if err := driver.Cleanup(); err != nil {
		return err
	}

	if !r.isVeryVerbose {
		r.io.OverwriteError("", false, -1, io.Normal)
	}

	if n, err := r.Count(); err != nil || n == 0 {
		if err != nil {
			return err
		}

		return &repository.InvalidRepositoryError{Message: "No valid composer.json was found in any branch or tag of " + util.SanitizeURL(r.url) + ", could not load a package from it."}
	}

	if defaultLoader {
		r.scan = &vcsScan{
			driver:                     driver,
			packageName:                r.packageName,
			packages:                   r.loading,
			branchErrorOccurred:        r.branchErrorOccurred,
			emptyReferences:            r.emptyReferences,
			versionTransportExceptions: r.versionTransportExceptions,
			rootRequiredBranches:       r.rootRequiredBranches,
		}
	}
	r.loading = nil

	return nil
}

// load loads the package of data, recording data for the scan.
func (r *VcsRepository) load(data *php.Array) (pkg.PackageInterface, error) {
	p, err := r.loader.Load(data, pkg.ClassCompletePackage)
	if err != nil {
		return nil, err
	}
	r.loading = append(r.loading, data.Clone())

	return p, nil
}

// InheritState implements repository.StateInheritor: a repository of the
// same configuration, read with the default drivers and loader and no
// version cache, passes on its scan, from which this one loads its
// packages when initialized instead of reading the repository again, as
// long as the root package requires the same branches of it.
func (r *VcsRepository) InheritState(previous repository.RepositoryInterface) bool {
	prev, ok := previous.(*VcsRepository)
	if !ok || prev.url != r.url || prev.scan == nil || !php.StrictEquals(prev.repoConfig, r.repoConfig) ||
		!r.defaultDrivers || !prev.defaultDrivers || r.versionCache != nil || prev.versionCache != nil {
		return false
	}
	r.inherited = prev.scan

	return true
}

// loadScan loads the packages of scan, and takes on what else it learnt.
func (r *VcsRepository) loadScan(scan *vcsScan) error {
	r.driver = scan.driver
	r.packageName = scan.packageName
	r.branchErrorOccurred = scan.branchErrorOccurred
	r.emptyReferences = slices.Clone(scan.emptyReferences)
	r.versionTransportExceptions = scan.versionTransportExceptions
	r.versionParser = pkg.NewVersionParser()
	r.loader = loader.NewArrayLoader(r.versionParser, false)
	for _, data := range scan.packages {
		p, err := r.loader.Load(data.Clone(), pkg.ClassCompletePackage)
		if err != nil {
			return err
		}
		if err := r.AddPackage(p); err != nil {
			return err
		}
	}
	r.scan = scan

	return nil
}

// readRootComposerJSON reads the package name from the composer.json of
// the root identifier, and reports whether there is one.
func (r *VcsRepository) readRootComposerJSON(driver Driver) (bool, error) {
	has, err := func() (bool, error) {
		root, err := driver.RootIdentifier()
		if err != nil {
			return false, err
		}

		has, err := driver.HasComposerFile(root)
		if err != nil || !has {
			return false, err
		}

		data, err := driver.ComposerInformation(root)
		if err != nil {
			return true, err
		}

		r.packageName = ""
		if name, _ := data.Get("name"); php.ToBool(name) {
			r.packageName = php.ToString(name)
		}

		return true, nil
	}()
	if err == nil {
		return has, nil
	}

	if phperr.InstanceOf(err, `Composer\Exception\SecurityException`) {
		return has, err
	}
	if e, ok := asTransportError(err); ok && shouldRethrowTransportException(e) {
		return has, err
	}

	if r.isVeryVerbose {
		root, rerr := driver.RootIdentifier()
		if rerr != nil {
			return has, rerr
		}

		r.io.WriteError("<error>Skipped parsing "+root+", "+err.Error()+"</error>", true, io.Normal)
	}

	return has, nil
}

var (
	devSuffix       = php.MustCompile(`{[.-]?dev$}i`)
	devPrefixSuffix = php.MustCompile(`{(^dev-|[.-]?dev$)}i`)
	nines           = php.MustCompile(`{(\.9{7})+}`)
)

// loadTags adds the packages of the driver's tags.
func (r *VcsRepository) loadTags(driver Driver) error {
	tags, err := driver.Tags()
	if err != nil {
		return err
	}

	for k, v := range tags.All() {
		tag := k.String()
		identifier := php.ToString(v)
		msg := "Reading composer.json of <info>" + r.label() + "</info> (<comment>" + console.Escape(tag) + "</comment>)"

		// strip the release- prefix from tags if present
		tag = strings.ReplaceAll(tag, "release-", "")

		cachedPackage, absent, err := r.cachedPackageVersion(tag, identifier, false)
		if err != nil {
			return err
		}

		if cachedPackage != nil {
			if err := r.AddPackage(cachedPackage); err != nil {
				return err
			}

			continue
		}

		if absent {
			r.emptyReferences = append(r.emptyReferences, identifier)

			continue
		}

		parsedTag, err := r.versionParser.Normalize(tag)
		if err != nil || parsedTag == "" {
			r.writeVeryVerbose("<warning>Skipped tag " + console.Escape(tag) + ", invalid tag name</warning>")

			continue
		}

		r.writeVerbose(msg)

		if err := r.loadTag(driver, tag, identifier, parsedTag); err != nil {
			if phperr.InstanceOf(err, `Composer\Exception\SecurityException`) {
				return err
			}

			e, isTransport := asTransportError(err)
			if isTransport {
				r.versionTransportExceptions.Tags.Set(tag, e)
				if e.Code == 404 {
					r.emptyReferences = append(r.emptyReferences, identifier)
				}

				if shouldRethrowTransportException(e) {
					return err
				}

				r.writeVeryVerbose("<warning>Skipped tag " + console.Escape(tag) + ", no composer file was found (" + strconv.Itoa(e.Code) + " HTTP status code)</warning>")
			} else {
				r.writeVeryVerbose("<warning>Skipped tag " + console.Escape(tag) + ", " + err.Error() + "</warning>")
			}
		}
	}

	return nil
}

// loadTag is the try block of initialize()'s tag loop: it adds the
// package of the tag, unless it is skipped.
func (r *VcsRepository) loadTag(driver Driver, tag, identifier, parsedTag string) error {
	data, err := driver.ComposerInformation(identifier)
	if err != nil {
		return err
	}

	if data == nil {
		r.writeVeryVerbose("<warning>Skipped tag " + console.Escape(tag) + ", no composer file</warning>")
		r.emptyReferences = append(r.emptyReferences, identifier)

		return nil
	}

	data = data.Clone()

	// manually versioned package
	if v, _ := data.Get("version"); v != nil {
		normalized, err := r.versionParser.Normalize(php.ToString(v))
		if err != nil {
			return err
		}

		data.Set("version_normalized", normalized)
	} else {
		// auto-versioned package, read value from tag
		data.Set("version", tag)
		data.Set("version_normalized", parsedTag)
	}

	// make sure tag packages have no -dev flag
	data.Set("version", replaceInfallible(devSuffix, "", pathString(data, "version")))
	versionNormalized := replaceInfallible(devPrefixSuffix, "", pathString(data, "version_normalized"))
	data.Set("version_normalized", versionNormalized)

	// make sure tag do not contain the default-branch marker
	data.Delete("default-branch")

	// broken package, version doesn't match tag
	if versionNormalized != parsedTag {
		// Constant work per start position: Preg::isMatch cannot throw.
		if hasDev, _ := devPrefixSuffix.IsMatch(parsedTag); hasDev {
			r.writeVeryVerbose("<warning>Skipped tag " + console.Escape(tag) + ", invalid tag name, tags can not use dev prefixes or suffixes</warning>")
		} else {
			r.writeVeryVerbose("<warning>Skipped tag " + console.Escape(tag) + ", tag (" + parsedTag + ") does not match version (" + versionNormalized + ") in composer.json</warning>")
		}

		return nil
	}

	tagPackageName := r.packageName
	if tagPackageName == "" {
		tagPackageName = pathString(data, "name")
	}

	constraint, err := r.versionParser.ParseConstraints(versionNormalized)
	if err != nil {
		return err
	}

	existingPackage, err := r.FindPackage(tagPackageName, constraint)
	if err != nil {
		return err
	}

	if existingPackage != nil {
		r.writeVeryVerbose("<warning>Skipped tag " + console.Escape(tag) + ", it conflicts with an another tag (" + existingPackage.PrettyVersion() + ") as both resolve to " + versionNormalized + " internally</warning>")

		return nil
	}

	r.writeVeryVerbose("Importing tag " + tag + " (" + versionNormalized + ")")

	p, err := r.load(r.preProcess(driver, data, identifier))
	if err != nil {
		return err
	}

	return r.AddPackage(p)
}

// loadBranches adds the packages of the driver's branches, the root
// identifier's first when it has a composer.json.
func (r *VcsRepository) loadBranches(driver Driver, hasRootIdentifierComposerJSON bool) error {
	branches, err := driver.Branches()
	if err != nil {
		return err
	}

	root, err := driver.RootIdentifier()
	if err != nil {
		return err
	}

	// make sure the root identifier branch gets loaded first
	if hasRootIdentifierComposerJSON {
		if v, _ := branches.Get(root); v != nil {
			first := php.NewArray()
			first.Set(root, v)

			plus, err := php.Add(first, branches)
			if err != nil {
				return err
			}

			branches, _ = plus.(*php.Array)
		}
	}

	branches, err = r.filterBranches(branches, root)
	if err != nil {
		return err
	}

	for k, v := range branches.All() {
		branch := k.String()
		identifier := php.ToString(v)
		msg := "Reading composer.json of <info>" + r.label() + "</info> (<comment>" + console.Escape(branch) + "</comment>)"
		r.writeVerbose(msg)

		parsedBranch, ok := r.validateBranch(branch)
		if !ok {
			r.writeVeryVerbose("<warning>Skipped branch " + console.Escape(branch) + ", invalid name</warning>")

			continue
		}

		var version string

		// make sure branch packages have a dev flag
		if strings.HasPrefix(parsedBranch, "dev-") || parsedBranch == pkg.DefaultBranchAlias {
			version = "dev-" + strings.ReplaceAll(branch, "#", "+")
			parsedBranch = strings.ReplaceAll(parsedBranch, "#", "+")
		} else {
			prefix := ""
			if strings.HasPrefix(branch, "v") {
				prefix = "v"
			}

			replaced, err := replace(nines, ".x", parsedBranch)
			if err != nil {
				return err
			}
			version = prefix + replaced
		}

		isDefaultBranch := root == branch

		cachedPackage, absent, err := r.cachedPackageVersion(version, identifier, isDefaultBranch)
		if err != nil {
			return err
		}

		if cachedPackage != nil {
			if err := r.AddPackage(cachedPackage); err != nil {
				return err
			}

			continue
		}

		if absent {
			r.emptyReferences = append(r.emptyReferences, identifier)

			continue
		}

		err = r.loadBranch(driver, branch, identifier, version, parsedBranch, isDefaultBranch)
		if err == nil {
			continue
		}

		if phperr.InstanceOf(err, `Composer\Exception\SecurityException`) {
			return err
		}

		if e, ok := asTransportError(err); ok {
			r.versionTransportExceptions.Branches.Set(branch, e)
			if e.Code == 404 {
				r.emptyReferences = append(r.emptyReferences, identifier)
			}

			if shouldRethrowTransportException(e) {
				return err
			}

			r.writeVeryVerbose("<warning>Skipped branch " + console.Escape(branch) + ", no composer file was found (" + strconv.Itoa(e.Code) + " HTTP status code)</warning>")

			continue
		}

		if !r.isVeryVerbose {
			r.io.WriteError("", true, io.Normal)
		}

		r.branchErrorOccurred = true
		r.io.WriteError("<error>Skipped branch "+console.Escape(branch)+", "+err.Error()+"</error>", true, io.Normal)
		r.io.WriteError("", true, io.Normal)
	}

	return nil
}

// loadBranch is the try block of initialize()'s branch loop: it adds the
// package of the branch, unless it has no composer.json.
func (r *VcsRepository) loadBranch(driver Driver, branch, identifier, version, parsedBranch string, isDefaultBranch bool) error {
	data, err := driver.ComposerInformation(identifier)
	if err != nil {
		return err
	}

	if data == nil {
		r.writeVeryVerbose("<warning>Skipped branch " + console.Escape(branch) + ", no composer file</warning>")
		r.emptyReferences = append(r.emptyReferences, identifier)

		return nil
	}

	data = data.Clone()

	// branches are always auto-versioned, read value from branch name
	data.Set("version", version)
	data.Set("version_normalized", parsedBranch)

	data.Delete("default-branch")
	if isDefaultBranch {
		data.Set("default-branch", true)
	}

	r.writeVeryVerbose("Importing branch " + branch + " (" + version + ")")

	packageData := r.preProcess(driver, data, identifier)

	p, err := r.load(packageData)
	if err != nil {
		return err
	}

	if l, ok := r.loader.(*loader.ValidatingArrayLoader); ok && len(l.Warnings()) > 0 {
		return loader.NewInvalidPackageError(l.Errors(), l.Warnings(), packageData)
	}

	return r.AddPackage(p)
}

// preProcess ports preProcess: the name of the root identifier's package
// for every package (so that a package can be renamed in one place and
// all old tags will still be installable using that new name without
// requiring re-tagging), and the driver's dist and source unless
// composer.json has them.
func (r *VcsRepository) preProcess(driver Driver, data *php.Array, identifier string) *php.Array {
	// only a Composer repository can vouch for a publication date, the
	// package's own composer.json cannot
	data.Delete("published-time")

	if r.packageName != "" {
		data.Set("name", r.packageName)
	} else {
		name, _ := data.Get("name")
		data.Set("name", name)
	}

	if data.Path("dist") == nil {
		data.Set("dist", nullable(driver.Dist(identifier)))
	}

	if data.Path("source") == nil {
		data.Set("source", nullable(driver.Source(identifier)))
	}

	// if custom dist info is provided but does not provide a reference, copy the source reference to it
	if dist, ok := data.GetArray("dist"); ok && dist.Path("reference") == nil && data.Path("source", "reference") != nil {
		dist.Set("reference", data.Path("source", "reference"))
	}

	return data
}

// filterBranches ports filterBranches: the branches matching
// "only-branches" and not matching "exclude-branches", the default branch
// always kept and branches required by the root package bypassing
// "only-branches".
func (r *VcsRepository) filterBranches(branches *php.Array, rootIdentifier string) (*php.Array, error) {
	if r.onlyBranchesRegex == nil && r.excludeBranchesRegex == nil {
		return branches, nil
	}

	for _, k := range branches.Keys() {
		branch := k.String()
		v, _ := branches.GetKey(k)
		// svn's root identifier is the trunk identifier (e.g. /trunk/@123)
		// and not a branch name
		if branch == rootIdentifier || php.ToString(v) == rootIdentifier {
			continue
		}

		reason, err := r.branchFilterReason(branch)
		if err != nil {
			return nil, err
		}
		if reason == "" {
			continue
		}
		if r.isVeryVerbose {
			r.io.WriteError("<warning>Skipped branch "+console.Escape(branch)+", "+reason+"</warning>", true, io.Normal)
		}

		branches.DeleteKey(k)
	}

	return branches, nil
}

func (r *VcsRepository) branchFilterReason(branch string) (string, error) {
	if r.onlyBranchesRegex != nil {
		matched, err := r.onlyBranchesRegex.IsMatch(branch)
		if err != nil {
			return "", err
		}
		if !matched && !r.isRequiredByRoot(branch) {
			return "not matching the only-branches filter", nil
		}
	}
	if r.excludeBranchesRegex != nil {
		matched, err := r.excludeBranchesRegex.IsMatch(branch)
		if err != nil {
			return "", err
		}
		if matched {
			return "matching the exclude-branches filter", nil
		}
	}

	return "", nil
}

// isRequiredByRoot ports isRequiredByRoot: whether the root package
// requires branch of this repository's package.
func (r *VcsRepository) isRequiredByRoot(branch string) bool {
	// without a known package name we can't tell which requirements apply to this repo
	if r.packageName == "" {
		return false
	}

	required := r.rootRequiredBranches[strings.ToLower(r.packageName)]
	if len(required) == 0 {
		return false
	}

	// match the version initialize() loads, which turns # into +
	return slices.Contains(required, strings.ReplaceAll(r.versionParser.NormalizeBranch(branch), "#", "+"))
}

func (r *VcsRepository) createBranchFilterRegex(key string) (*php.Regexp, error) {
	value := r.repoConfig.At(key)
	if value == nil {
		return nil, nil
	}
	list, isArray := value.(*php.Array)
	if !isArray {
		return nil, branchFilterTypeError(key, r.url)
	}
	names := make([]string, 0, list.Len())
	for _, v := range list.All() {
		name, isString := v.(string)
		if !isString {
			return nil, branchFilterTypeError(key, r.url)
		}
		names = append(names, name)
	}
	if key == "exclude-branches" && len(names) == 0 {
		return nil, nil
	}

	// branch names are case-sensitive, unlike package names
	return php.Compile(pkg.PackageNamesToRegexp(names, `{^(?:%s)$}D`))
}

func branchFilterTypeError(key, url string) error {
	return &util.InvalidArgumentError{Message: `"` + key + `" key for repository ` + util.SanitizeURL(url) + ` should be an array of strings`}
}

// nullable keeps a nil array PHP's null in an array value.
func nullable(a *php.Array) any {
	if a == nil {
		return nil
	}

	return a
}

// validateBranch ports validateBranch: the normalized branch, false when
// its name conflicts with constraints.
func (r *VcsRepository) validateBranch(branch string) (string, bool) {
	normalizedBranch := r.versionParser.NormalizeBranch(branch)

	// validate that the branch name has no weird characters conflicting with constraints
	if _, err := r.versionParser.ParseConstraints(normalizedBranch); err != nil || normalizedBranch == "" {
		return "", false
	}

	return normalizedBranch, true
}

// cachedPackageVersion ports getCachedPackageVersion: the package of the
// version cache, nil without one; absent is PHP's false (the cache knows
// there is no composer.json).
func (r *VcsRepository) cachedPackageVersion(version, identifier string, isDefaultBranch bool) (p pkg.PackageInterface, absent bool, err error) {
	if r.versionCache == nil {
		return nil, false, nil
	}

	cached := r.versionCache.VersionPackage(version, identifier)
	if cached == false {
		r.writeVeryVerbose("<warning>Skipped " + console.Escape(version) + ", no composer file (cached from ref " + identifier + ")</warning>")

		return nil, true, nil
	}

	cachedPackage, _ := cached.(*php.Array)
	if cachedPackage == nil || cachedPackage.Len() == 0 {
		return nil, false, nil
	}

	r.writeVerbose("Found cached composer.json of <info>" + r.label() + "</info> (<comment>" + console.Escape(version) + "</comment>)")

	cachedPackage = cachedPackage.Clone()
	cachedPackage.Delete("default-branch")

	if isDefaultBranch {
		cachedPackage.Set("default-branch", true)
	}

	versionNormalized := pathString(cachedPackage, "version_normalized")

	constraint, err := semver.NewConstraint("=", versionNormalized)
	if err != nil {
		return nil, false, err
	}

	existingPackage, err := r.FindPackage(pathString(cachedPackage, "name"), constraint)
	if err != nil {
		return nil, false, err
	}

	if existingPackage != nil {
		r.writeVeryVerbose("<warning>Skipped cached version " + console.Escape(version) + ", it conflicts with an another tag (" + existingPackage.PrettyVersion() + ") as both resolve to " + versionNormalized + " internally</warning>")

		return nil, false, nil
	}

	p, err = r.load(cachedPackage)

	return p, false, err
}

// shouldRethrowTransportException ports shouldRethrowTransportException:
// authentication, rate limit and server errors abort the scan.
func shouldRethrowTransportException(e *util.TransportError) bool {
	return e.Code == 401 || e.Code == 403 || e.Code == 429 || e.Code >= 500
}
