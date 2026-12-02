// Ports nothing: the metadata a pool builder is about to load, fetched and
// decoded ahead of its waves (deliberate deviation 3, speed).

package composerrepo

import (
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/pkg/loader"
	"github.com/stubbedev/maestro/internal/pkg/version"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/semver"
	"github.com/stubbedev/maestro/internal/util/http"
)

var _ repository.LoadSpeculator = (*ComposerRepository)(nil)

// responsePrefetcher is the part of HttpDownloader that starts requests
// ahead and lets a speculative reader see their responses.
type responsePrefetcher interface {
	http.Prefetcher
	PrefetchResponse(url string, options *php.Array) func() (status int, body string, ok bool)
}

// SpeculateLoads implements repository.LoadSpeculator for v2 metadata.
//
// The pool builder loads a name's versions that match the constraints it
// is required with, then the names those versions require, one round
// trip per level of the dependency graph. The speculation walks the same
// graph on other goroutines, as fast as the responses come: it requests
// each name's metadata files as loadAsyncPackages will (the requests are
// prefetched: the later loads take their responses), decodes them, and
// follows the requirements of the versions loadAsyncPackages would accept
// for the constraints seen so far. The decoded files are handed to the
// loads that read them (decodedFiles), and the constraints it parses go
// to the repository's parser cache, where the loader finds them.
//
// It only reads the repository's immutable state, the cache files (no
// output) and its own; what the loads do, print and return is unchanged.
func (r *ComposerRepository) SpeculateLoads(roots *repository.ConstraintMap, skip func(name string) bool, acceptableStabilities, stabilityFlags *php.Array) (stop func()) {
	p, ok := r.prefetcher().(responsePrefetcher)
	if !ok || r.options == nil {
		return func() {}
	}

	s := &speculation{
		r:           r,
		p:           p,
		roots:       roots,
		options:     r.options.Clone(),
		peek:        r.cache.Peeker(),
		stabilities: acceptableStabilities,
		flags:       stabilityFlags,
		skip:        skip,
		gen:         r.decoded.startSpeculation(),
		slots:       make(chan struct{}, runtime.GOMAXPROCS(0)),
		names:       map[string]*speculatedName{},
		followed:    map[speculatedLink]struct{}{},
	}
	if r.observe.speculation != nil {
		r.observe.speculation(s)
	}
	if metadataURL, notifyURL, notifyOK := r.aheadRoot(p); metadataURL != "" {
		s.begin(metadataURL, notifyURL, notifyOK)
	} else if !r.rootLoaded {
		// no cached root file to take the metadata URL from: the
		// speculation begins once the loads have loaded it
		r.pendingSpeculation = s
	}

	return func() {
		s.stopped.Store(true)
		if r.pendingSpeculation == s {
			r.pendingSpeculation = nil
		}
		r.decoded.stopSpeculation(s.gen)
	}
}

// rootFileLoaded starts what waited for the root file to be loaded: the
// metadata requests PrefetchPackages could not start and the speculation
// SpeculateLoads could not begin, for want of a metadata URL.
func (r *ComposerRepository) rootFileLoaded() {
	if pending := r.pendingPrefetch; pending != nil {
		r.pendingPrefetch = nil
		if r.lazyProvidersURL != "" {
			pending()
		}
	}
	if s := r.pendingSpeculation; s != nil {
		r.pendingSpeculation = nil
		if r.lazyProvidersURL != "" {
			s.begin(r.lazyProvidersURL, r.notifyURL, true)
		}
	}
}

// begin starts the speculation's walk from its roots, with the metadata
// URL and the notify URL to build packages with (notifyOK false: none
// are built ahead).
func (s *speculation) begin(metadataURL, notifyURL string, notifyOK bool) {
	s.metadataURL, s.notifyURL, s.prebuildOK = metadataURL, notifyURL, notifyOK
	for name, constraint := range s.roots.All() {
		s.want(name, constraint, true)
	}
}

// speculation is a SpeculateLoads walk.
type speculation struct {
	r           *ComposerRepository
	p           responsePrefetcher
	roots       *repository.ConstraintMap
	metadataURL string
	notifyURL   string
	prebuildOK  bool
	options     *php.Array
	peek        func(file string) (string, bool)
	stabilities *php.Array
	flags       *php.Array
	skip        func(name string) bool
	gen         int
	stopped     atomic.Bool
	// slots bound the goroutines decoding and scanning at once; busy
	// counts the goroutines.
	slots chan struct{}
	busy  sync.WaitGroup

	mu    sync.Mutex
	names map[string]*speculatedName
	// followed are the requirements followed.
	followed map[speculatedLink]struct{}
}

// speculatedName is the speculation's state for a package name: its
// versions once its files are loaded, the constraints it is required
// with.
type speculatedName struct {
	loaded      bool
	versions    []*speculatedVersion
	constraints []semver.ConstraintInterface
}

// speculatedVersion is what the speculation needs of a version: what
// isVersionAcceptable looks at (whether the version and its alias have
// an acceptable stability), and its requirements, followed once a
// constraint accepts it.
type speculatedVersion struct {
	index               int // in the file's version list
	normalized          string
	alias               string // "" for none
	stable, aliasStable bool
	requires            []speculatedLink
	followed            atomic.Bool
}

type speculatedLink struct {
	target, constraint string
}

// want notes that name is required with constraint (nil: any): its files
// are loaded the first time, its versions scanned for constraint once
// they are.
func (s *speculation) want(name string, constraint semver.ConstraintInterface, now bool) {
	name = php.Strtolower(name)
	if s.stopped.Load() || pkg.IsPlatformPackage(name) || name == "__root__" || s.skip(name) {
		return
	}

	s.mu.Lock()
	st, ok := s.names[name]
	if !ok {
		st = &speculatedName{constraints: []semver.ConstraintInterface{constraint}}
		s.names[name] = st
		s.mu.Unlock()

		if now {
			files := s.requestFiles(name)
			s.busy.Go(func() { s.load(name, st, files) })
		} else {
			s.busy.Go(func() { s.load(name, st, s.requestFiles(name)) })
		}

		return
	}
	st.constraints = append(st.constraints, constraint)
	if !st.loaded {
		s.mu.Unlock()

		return
	}
	versions := st.versions
	s.mu.Unlock()

	s.busy.Go(func() { s.scan(versions, constraint) })
}

// conditionalOptions is ComposerRepository.conditionalOptions with the
// speculation's copy of the options.
func (s *speculation) conditionalOptions(cached string) *php.Array {
	if lastModified := lastModifiedOf(cached); lastModified != "" {
		return withIfModifiedSince(s.options, lastModified)
	}

	return s.options
}

// speculatedFile is a metadata file of a name the speculation loads: its
// cached copy ("" for none), and the prefetched request for it (nil when
// the loads requested it already: a request made again would not be
// taken, so the cached copy stands for it).
type speculatedFile struct {
	cacheKey, cached string
	response         func() (int, string, bool)
	versions         []*speculatedVersion
	// exact: versions tell what buildPackages decides for every version
	// (see versionsOf)
	exact bool
	// json and data are the file decoded last, data until it is handed
	// over; store stores it in the decoded cache (nil: no need)
	json  string
	data  *p2File
	store func()
	// expected tells the loads that the cached copy was handed over, or
	// will not be (see decodedFiles.expect); nil when not expected
	expected func()
}

// handedOver calls f.expected, if any.
func (f *speculatedFile) handedOver() {
	if f.expected != nil {
		f.expected()
	}
}

// requestFiles reads name's cached files and starts their requests.
func (s *speculation) requestFiles(name string) []*speculatedFile {
	var files []*speculatedFile
	for _, fileName := range metadataFiles(name, s.stabilities, s.flags) {
		url := strings.ReplaceAll(s.metadataURL, "%package%", fileName)
		f := &speculatedFile{cacheKey: "provider-" + php.Strtr(fileName, "/", "~") + ".json"}
		f.cached, _ = s.peek(f.cacheKey)
		if f.cached != "" && !s.stopped.Load() {
			// the loads wait for it (load hands the cached copies over
			// first when all of them are cached)
			f.expected = s.r.decoded.expect(s.gen, f.cacheKey, f.cached)
		}
		if !s.r.decoded.wasRequested(url) {
			f.response = s.p.PrefetchResponse(url, s.conditionalOptions(f.cached))
		}
		files = append(files, f)
	}

	return files
}

// load decodes name's files, then scans its versions for the
// constraints seen. When the files are cached, it goes on with the cached
// copies at once (in a warm cache most requests answer that they did not
// change), and scans again what a request answers with a new file.
func (s *speculation) load(name string, st *speculatedName, files []*speculatedFile) {
	allCached := true
	for _, f := range files {
		allCached = allCached && f.cached != ""
	}
	defer func() {
		for _, f := range files {
			f.handedOver()
		}
	}()
	if !allCached {
		// nothing is handed over before the responses come: the loads do
		// not wait for them
		for _, f := range files {
			f.handedOver()
		}
	}

	// decode reads f's versions from json; handOver builds its packages
	// and offers the decoded file to the loads, after the versions were
	// scanned (the next level's requests come first)
	decode := func(f *speculatedFile, json string) {
		f.json, f.data, f.versions, f.exact, f.store = json, nil, nil, false, nil
		if json == "" || s.stopped.Load() {
			return
		}
		s.slots <- struct{}{}
		defer func() { <-s.slots }()

		if json == f.cached {
			// the decoded file is stored once handed over, after the
			// next level's requests
			f.data, f.store = s.r.decodeCached(f.cacheKey, json)
		} else {
			f.data = eagerFile(decodeArray(json))
		}
		if f.data != nil {
			f.versions, f.exact = s.versionsOf(name, f.data)
		}
	}
	handOver := func(f *speculatedFile) {
		if f.data == nil || s.stopped.Load() {
			return
		}
		s.slots <- struct{}{}
		defer func() { <-s.slots }()

		pre := s.prebuild(name, f.data, f.versions, f.exact)
		if f.store != nil {
			f.store()
			f.store = nil
		}
		s.r.decoded.rememberSlim(f.cacheKey, f.json, f.data)
		s.r.decoded.offer(s.gen, f.cacheKey, f.json, f.data, pre)
		f.data = nil
	}
	publish := func() {
		var versions []*speculatedVersion
		for _, f := range files {
			versions = append(versions, f.versions...)
		}

		s.mu.Lock()
		st.loaded = true
		st.versions = versions
		constraints := slices.Clone(st.constraints)
		s.mu.Unlock()

		for _, constraint := range constraints {
			s.scan(versions, constraint)
		}
	}

	if allCached {
		for _, f := range files {
			decode(f, f.cached)
		}
		publish()
		for _, f := range files {
			handOver(f)
			f.handedOver()
		}
	}

	changed := !allCached
	for _, f := range files {
		json := f.cached
		if f.response != nil {
			switch status, body, ok := f.response(); {
			case ok && status == 200:
				json = body
			case ok && status == 404:
				json = ""
			}
		}
		if json != f.cached || !allCached {
			decode(f, json)
			changed = true
		}
	}
	if changed {
		publish()
		for _, f := range files {
			handOver(f)
		}
	}
}

// prebuilt are the packages a speculation built ahead from the versions of
// name in a metadata file (minified, as expandEach expands it), by their
// index in the version list, as createPackages builds them in a
// repository whose notify URL is notifyURL; and, when they are exact, the
// versions the speculation read from the list, so that a load decides
// which versions it builds without expanding the list again (see
// buildPackages).
type prebuilt struct {
	name      string
	notifyURL string
	packages  map[int]pkg.PackageInterface

	// versions (nil when not exact) are the versions with an acceptable
	// stability (stabilities, flags) of a list of count versions, in
	// order; each has its version_normalized and its branch alias
	versions           []*speculatedVersion
	count              int
	stabilities, flags *php.Array
}

// versionsFor returns the exact versions of name's list of count
// versions, read with the stabilities a load of it accepts; nil when
// there are none (the load reads the list itself).
func (p *prebuilt) versionsFor(name string, count int, stabilities, flags *php.Array) []*speculatedVersion {
	if p == nil || p.versions == nil || p.name != name || p.count != count || p.stabilities != stabilities || p.flags != flags {
		return nil
	}

	return p.versions
}

// take returns, once, the package built from the version at index i, for
// a load of name in a repository whose notify URL is notifyURL; nil when
// there is none that load would build alike.
func (p *prebuilt) take(name, notifyURL string, i int) pkg.PackageInterface {
	if p == nil || p.name != name || p.notifyURL != notifyURL {
		return nil
	}
	built := p.packages[i]
	delete(p.packages, i)

	return built
}

// prebuild builds the packages createPackages would build from name's
// versions in file that the scans accepted (versions): from each version
// (the file is not changed) given the notification-url createPackages
// gives it, with the repository's loader, before the mirrors and transport
// options (configureLoaded) which the load applies. Versions without a
// version_normalized, which the load normalizes first, and versions the
// loader refuses are left to the load. A version the file's index tells
// loads as a skeleton is built as one (loader.LoadSkeleton). exact
// versions are kept for the load.
func (s *speculation) prebuild(name string, file *p2File, versions []*speculatedVersion, exact bool) *prebuilt {
	if file.at("minified") != "composer/2.0" {
		return nil
	}
	idx := file.index(name)
	var raw *php.Array
	count := 0
	if idx != nil {
		count = len(idx.scanned)
	} else {
		var ok bool
		if raw, ok = file.versions(name).(*php.Array); !ok {
			return nil
		}
		count = raw.Len()
	}
	pre := &prebuilt{name: name, notifyURL: s.notifyURL}
	if exact {
		pre.versions, pre.count, pre.stabilities, pre.flags = versions, count, s.stabilities, s.flags
	}

	accepted := map[int]bool{}
	last := -1
	if s.prebuildOK {
		for _, v := range versions {
			if v.followed.Load() {
				accepted[v.index] = true
				last = max(last, v.index)
			}
		}
	}
	if len(accepted) == 0 {
		return pre.orNil()
	}

	notifyURL := notificationURL(s.notifyURL)
	packages := map[int]pkg.PackageInterface{}
	batch := s.r.loader.Batch()
	// load builds the package of version v (left as it was), at index i,
	// and tells whether v loads as a skeleton (fitUnknown: not loaded)
	load := func(i int, v *php.Array) byte {
		if normalized := v.At("version_normalized"); normalized == nil || normalized == pkg.DefaultBranchAlias {
			return fitUnknown
		}

		var (
			p   pkg.PackageInterface
			err error
		)
		withNotificationURL(v, notifyURL, func() { p, err = batch.Load(v) })
		if err != nil {
			// a version the loader refuses is left to the load
			batch = s.r.loader.Batch()

			return fitNo
		}
		packages[i] = p
		if loader.LoadedFits(v) {
			return fitYes
		}

		return fitNo
	}

	if idx != nil {
		for i := range last + 1 {
			if !accepted[i] {
				continue
			}
			if skeleton := idx.skeleton(i); skeleton != nil {
				if normalized := skeleton.At("version_normalized"); normalized == nil || normalized == pkg.DefaultBranchAlias {
					continue
				}
				p, err := batch.LoadSkeleton(skeleton, file.slot.loadedVersion(name, i, notifyURL))
				if err != nil {
					batch = s.r.loader.Batch()

					continue
				}
				packages[i] = p

				continue
			}
			if v, ok := file.slot.expanded(name, i); ok {
				load(i, v)
			}
		}
	} else {
		// each version is loaded as the expansion gives it, without a
		// copy: it has the notification-url createPackages gives it only
		// for the time of the load (the loader does not keep the array).
		// The whole list is expanded for the index of the file's slot,
		// which takes what the loads tell.
		items := raw.Values()
		index := file.draft(name).builder(items)
		i := -1
		_, _ = expandEach(items, func(v *php.Array, _ func() *php.Array) error {
			i++
			if index == nil && i > last {
				return errStopExpanding
			}
			fits := fitUnknown
			if accepted[i] {
				fits = load(i, v)
			}
			if index != nil && !index.add(v, fits) {
				index = nil
			}

			return nil
		})
	}
	if len(packages) > 0 {
		pre.packages = packages
	}

	return pre.orNil()
}

// orNil is p, or nil when it holds neither packages nor versions.
func (p *prebuilt) orNil() *prebuilt {
	if p.packages == nil && p.versions == nil {
		return nil
	}

	return p
}

// versionsOf reads name's versions from a decoded metadata file, as
// loadAsyncPackages does, without changing it. exact tells that the
// list is minified and the versions are what buildPackages reads of it,
// without the errors it may meet: every version has a version_normalized
// it uses as it is (a string, not the default branch's), and its branch
// alias reads without error and is not "0" (falsy for PHP).
func (s *speculation) versionsOf(name string, file *p2File) (versions []*speculatedVersion, exact bool) {
	if idx := file.index(name); idx != nil {
		return s.speculated(name, idx.scanned), idx.exact
	}
	raw, ok := file.versions(name).(*php.Array)
	if !ok {
		return nil, false
	}
	minified := file.at("minified") == "composer/2.0"
	scanned, exact, ok := scanVersions(raw.Values(), minified, s.r.versionParser, s.r.loader)
	if !ok {
		return nil, false
	}
	if d := file.draft(name); d != nil && minified {
		// the slot built from the file takes them
		d.scanned = scanned
	}

	return s.speculated(name, scanned), exact
}

// speculated are the versions of scanned with an acceptable stability.
func (s *speculation) speculated(name string, scanned []scannedVersion) []*speculatedVersion {
	return acceptedVersions(name, scanned, s.stabilities, s.flags)
}

// acceptedVersions are the versions of name, scanned, whose version or
// alias have an acceptable stability (stabilities and flags nil: any).
func acceptedVersions(name string, scanned []scannedVersion, stabilities, flags *php.Array) []*speculatedVersion {
	// by stability: a list's versions have a handful between them
	acceptable := map[string]bool{}
	stable := func(v string) bool {
		if stabilities == nil || flags == nil {
			return true
		}
		stability := semver.ParseStability(v)
		ok, seen := acceptable[stability]
		if !seen {
			ok = version.IsPackageAcceptable(stabilities, flags, []string{name}, stability)
			acceptable[stability] = ok
		}

		return ok
	}
	var versions []*speculatedVersion
	// versions share their unchanged require arrays
	links := map[*php.Array][]speculatedLink{}
	for index, v := range scanned {
		if v.skip {
			continue
		}
		normalizedStable := stable(v.normalized)
		aliasStable := v.alias != "" && stable(v.alias)
		if !normalizedStable && !aliasStable {
			continue
		}

		requires, ok := links[v.require]
		if !ok && v.require != nil {
			requires = make([]speculatedLink, 0, v.require.Len())
			for target, constraint := range v.require.All() {
				if c, ok := constraint.(string); ok {
					requires = append(requires, speculatedLink{target: php.Strtolower(target.String()), constraint: c})
				}
			}
			links[v.require] = requires
		}
		versions = append(versions, &speculatedVersion{index: index, normalized: v.normalized, alias: v.alias, requires: requires, stable: normalizedStable, aliasStable: aliasStable})
	}

	return versions
}

// scannedVersion is what versionsOf reads of a version, whatever
// stabilities are acceptable.
type scannedVersion struct {
	normalized, alias string
	require           *php.Array
	// exact: the version reads as buildPackages reads it (see versionsOf)
	exact bool
	// skip: the version is not an array, or has no version that
	// normalizes; versionsOf leaves it out
	skip bool
}

// scanVersion reads a version as versionsOf does.
func scanVersion(v *php.Array, parser *pkg.VersionParser, l *loader.ArrayLoader) scannedVersion {
	normalized, _ := v.At("version_normalized").(string)
	exact := true
	if normalized == "" || normalized == pkg.DefaultBranchAlias {
		exact = false
		var err error
		if normalized, err = parser.Normalize(php.ToString(v.At("version"))); err != nil {
			return scannedVersion{skip: true}
		}
	}
	alias, ok, err := l.GetBranchAlias(v)
	if err != nil || !ok {
		exact = exact && err == nil
		alias = ""
	} else if !php.Truthy(alias) {
		exact = false
	}
	require, _ := v.At("require").(*php.Array)

	return scannedVersion{normalized: normalized, alias: alias, require: require, exact: exact}
}

// scanVersions reads the versions of a version list (minified or not) as
// versionsOf does, by their index in the list; exact as versionsOf's. ok
// is false when expanding the list fails.
func scanVersions(items []any, minified bool, parser *pkg.VersionParser, l *loader.ArrayLoader) (scanned []scannedVersion, exact, ok bool) {
	exact = true
	add := func(v *php.Array) {
		sv := scanVersion(v, parser, l)
		exact = exact && sv.exact
		scanned = append(scanned, sv)
	}
	if minified {
		if ok, _ := expandEach(items, func(v *php.Array, _ func() *php.Array) error { add(v); return nil }); ok {
			return scanned, exact, true
		}
		var err error
		if items, err = expandVersions(items); err != nil {
			return nil, false, false
		}
	}
	scanned = scanned[:0]
	for _, item := range items {
		if v, ok := item.(*php.Array); ok {
			add(v)
		} else {
			scanned = append(scanned, scannedVersion{skip: true})
		}
	}

	return scanned, false, true
}

// scan follows the requirements of the versions loadAsyncPackages would
// accept for constraint (isVersionAcceptable).
func (s *speculation) scan(versions []*speculatedVersion, constraint semver.ConstraintInterface) {
	if s.stopped.Load() {
		return
	}

	matches := func(string) bool { return true }
	if constraint != nil {
		matches = semver.CompilingMatcher.Matcher(constraint, semver.OpEQ)
	}

	for _, v := range versions {
		if v.followed.Load() {
			continue
		}
		if accepted := (v.stable && matches(v.normalized)) || (v.aliasStable && matches(v.alias)); !accepted {
			continue
		}
		if v.followed.Swap(true) {
			continue
		}
		// the requirements not followed yet, taken under one lock
		s.mu.Lock()
		next := v.requires[:0:0]
		for _, link := range v.requires {
			if _, seen := s.followed[link]; !seen {
				s.followed[link] = struct{}{}
				next = append(next, link)
			}
		}
		s.mu.Unlock()

		for _, link := range next {
			parsed, err := s.r.versionParser.ParseConstraints(link.constraint)
			if err != nil {
				continue
			}
			s.want(link.target, parsed, false)
		}
	}
}
