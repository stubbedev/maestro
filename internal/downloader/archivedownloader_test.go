package downloader

import (
	"archive/tar"
	"errors"
	nethttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stubbedev/maestro/internal/archive"
	"github.com/stubbedev/maestro/internal/archive/archivetest"
	"github.com/stubbedev/maestro/internal/cache"
	"github.com/stubbedev/maestro/internal/config"
	"github.com/stubbedev/maestro/internal/console"
	mio "github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/phperr"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/resolver/operation"
	"github.com/stubbedev/maestro/internal/store"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/http"
	"github.com/stubbedev/maestro/internal/util/http/httpmock"
)

// Ports tests/Composer/Test/Downloader/ArchiveDownloaderTest.php,
// ZipDownloaderTest.php and XzDownloaderTest.php (the unzip/ZipArchive
// mechanics they mock are replaced by the native extraction; their
// observable assertions are kept), plus integration tests of the
// store-backed downloads against an HTTP server.

func TestArchiveDownloader_GetFileName(t *testing.T) {
	p := dummyPackage()
	p.SetDistURL(pkg.Str("http://example.com/script.js"))

	d, err := NewZipDownloader(Deps{IO: nullIO(), Config: getConfig(t, "vendor-dir", "/vendor"), HTTPDownloader: &fakeHTTP{}})
	if err != nil {
		t.Fatal(err)
	}

	first := d.ownFileName(p)
	if !regexp.MustCompile(`/vendor/composer/tmp-[a-z0-9]+\.js`).MatchString(first) {
		t.Fatalf("unexpected file name %q", first)
	}

	if second := d.ownFileName(p); second != first {
		t.Fatalf("file name changed: %q, %q", first, second)
	}

	if other := d.ownFileName(dummyPackage()); other == first {
		t.Fatal("another package object got the same file name")
	}
}

func newArchiveForURLs(t *testing.T) *ArchiveDownloader {
	t.Helper()

	d, err := NewZipDownloader(Deps{IO: nullIO(), Config: getConfig(t), HTTPDownloader: &fakeHTTP{}})
	if err != nil {
		t.Fatal(err)
	}

	return d
}

func TestArchiveDownloader_ProcessUrl(t *testing.T) {
	for _, expected := range []string{
		"https://github.com/composer/composer/zipball/master",
		"https://github.com/composer/composer/archive/master.tar.gz",
		"https://api.github.com/repos/composer/composer/zipball/master",
	} {
		if got, err := newArchiveForURLs(t).processURL(dummyPackage(), expected); err != nil || got != expected {
			t.Errorf("processUrl(%q) = %q", expected, got)
		}
	}
}

func TestArchiveDownloader_ProcessUrlRewriteDist(t *testing.T) {
	for _, url := range []string{
		"https://api.github.com/repos/composer/composer/zipball/master",
		"https://api.github.com/repos/composer/composer/tarball/master",
		"https://github.com/composer/composer/zipball/master",
		"https://www.github.com/composer/composer/tarball/master",
		"https://github.com/composer/composer/archive/master.zip",
		"https://github.com/composer/composer/archive/master.tar.gz",
	} {
		typ := "zip"
		if strings.Contains(url, "tar") {
			typ = "tar"
		}

		expected := "https://api.github.com/repos/composer/composer/" + typ + "ball/ref"

		p := dummyPackage()
		p.SetDistReference(pkg.Str("ref"))

		if got, err := newArchiveForURLs(t).processURL(p, url); err != nil || got != expected {
			t.Errorf("processUrl(%q) = %q, want %q", url, got, expected)
		}
	}
}

func TestArchiveDownloader_ProcessUrlRewriteBitbucketDist(t *testing.T) {
	for _, c := range [][2]string{
		{"https://bitbucket.org/davereid/drush-virtualhost/get/77ca490c26ac818e024d1138aa8bd3677d1ef21f", "zip"},
		{"https://bitbucket.org/davereid/drush-virtualhost/get/master", "tar.gz"},
		{"https://bitbucket.org/davereid/drush-virtualhost/get/v1.0", "tar.bz2"},
	} {
		url := c[0] + "." + c[1]
		expected := "https://bitbucket.org/davereid/drush-virtualhost/get/ref." + c[1]

		p := dummyPackage()
		p.SetDistReference(pkg.Str("ref"))

		if got, err := newArchiveForURLs(t).processURL(p, url); err != nil || got != expected {
			t.Errorf("processUrl(%q) = %q, want %q", url, got, expected)
		}
	}
}

// httpConfig gives the test configuration the HTTP layer's Config.
type httpConfig struct{ configAdapter }

func (c httpConfig) ProhibitURLByConfig(url string, ioi mio.IO, repoOptions *php.Array) error {
	return c.c.ProhibitURLByConfig(url, ioi, repoOptions)
}

func (httpConfig) ConfigSource() http.ConfigSource          { return nil }
func (httpConfig) AuthConfigSource() http.ConfigSource      { return nil }
func (httpConfig) LocalAuthConfigSource() http.ConfigSource { return nil }

// distServer serves dist archives by path and counts the requests.
type distServer struct {
	*httptest.Server
	files map[string][]byte
	hits  map[string]int
	mu    sync.Mutex
}

func newDistServer(t *testing.T, files map[string][]byte) *distServer {
	t.Helper()

	s := &distServer{files: files, hits: map[string]int{}}
	s.Server = httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		s.mu.Lock()
		s.hits[r.URL.Path]++
		data, ok := s.files[r.URL.Path]
		s.mu.Unlock()

		if !ok {
			nethttp.NotFound(w, r)

			return
		}

		_, _ = w.Write(data)
	}))
	t.Cleanup(s.Close)

	return s
}

func (s *distServer) requests(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.hits[path]
}

// project is one Composer project downloading through a set of archive
// downloaders that share a package store.
type project struct {
	t      *testing.T
	out    *mio.BufferIO
	loop   *http.Loop
	vendor string
	deps   Deps
}

type projectOptions struct {
	store *store.Store
	// cacheDir is the files cache (default <root>/cache/files).
	cacheDir  string
	verbosity console.Verbosity
	noCache   bool
	readOnly  bool
}

func newProject(t *testing.T, root string, opts projectOptions) *project {
	t.Helper()

	out := bufferIO(t, opts.verbosity)
	vendor := root + "/vendor"

	c := config.New(false, "")
	if err := c.Merge(php.ArrayOf("config", php.ArrayOf("vendor-dir", vendor, "secure-http", false)), "test"); err != nil {
		t.Fatal(err)
	}

	h, err := http.NewHttpDownloader(out, httpConfig{configAdapter{c}}, nil, true, httpmock.Runtime())
	if err != nil {
		t.Fatal(err)
	}

	process := asyncProcess()
	deps := Deps{IO: out, Config: configAdapter{c}, HTTPDownloader: h, Process: process, Filesystem: util.NewFilesystem(process), Store: opts.store, Metadata: NewMetadata()}

	if !opts.noCache {
		if opts.cacheDir == "" {
			opts.cacheDir = root + "/cache/files"
		}

		filesCache, err := cache.New(out, opts.cacheDir, "a-z0-9_./", nil, opts.readOnly)
		if err != nil {
			t.Fatal(err)
		}

		deps.Cache = filesCache
	}

	return &project{t: t, out: out, loop: http.NewLoop(h, process), vendor: vendor, deps: deps}
}

func newStore(t *testing.T) *store.Store {
	t.Helper()

	s, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

// install downloads and installs p as InstallationManager does: download,
// wait, prepare, install, cleanup.
func (pr *project) install(d Downloader, p pkg.PackageInterface) (string, error) {
	path := pr.vendor + "/" + p.PrettyName()

	// As DownloadManager::download() does: a junction needs its parent.
	if err := util.EnsureDirectoryExists(php.Dirname(path)); err != nil {
		return path, err
	}

	promise, err := d.Download(p, path, nil)
	if err != nil {
		return path, err
	}

	if err := pr.loop.Wait([]http.Waitable{promise}, nil); err != nil {
		return path, err
	}

	if err := await(d.Prepare(operation.TypeInstall, p, path, nil)); err != nil {
		return path, err
	}

	installErr := await(d.Install(p, path))

	if err := await(d.Cleanup(operation.TypeInstall, p, path, nil)); err != nil {
		return path, err
	}

	return path, installErr
}

func distPackage(url, typ string) *pkg.CompletePackage {
	p := getPackage("a/b", "1.0.0.0", "1.0.0")
	p.SetDistType(pkg.Str(typ))
	p.SetDistURL(pkg.Str(url))
	p.SetDistReference(pkg.Str("abc123"))

	return p
}

func githubZip() []byte {
	return archivetest.Zip("",
		archivetest.UnixDir("pkg-1a2b3c/", 0o755),
		archivetest.UnixFile("pkg-1a2b3c/composer.json", 0o644, `{"name":"a/b"}`),
		archivetest.UnixDir("pkg-1a2b3c/bin/", 0o755),
		archivetest.UnixFile("pkg-1a2b3c/bin/tool", 0o755, "#!/usr/bin/env php\n"),
	)
}

// downloadLines are the output lines, without the warning about the test
// server's plain http.
func downloadLines(out *mio.BufferIO) []string {
	return slices.DeleteFunc(outputLines(out), func(l string) bool {
		return strings.HasPrefix(l, "<warning>Warning: Accessing 127.0.0.1 over http")
	})
}

func checkTree(t *testing.T, path string) {
	t.Helper()

	data, err := os.ReadFile(path + "/composer.json")
	if err != nil || string(data) != `{"name":"a/b"}` {
		t.Fatalf("composer.json: %q, %v", data, err)
	}

	// Windows keeps no execute bits: every writable file is 0666 there.
	want := os.FileMode(0o755)
	if util.IsWindows() {
		want = 0o666
	}

	fi, err := os.Stat(path + "/bin/tool")
	if err != nil || fi.Mode().Perm() != want {
		t.Fatalf("bin/tool: %v, %v", fi, err)
	}
}

func checkNoLeftovers(t *testing.T, vendor string) {
	t.Helper()

	entries, _ := os.ReadDir(vendor + "/composer")
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}

		t.Fatalf("leftovers in vendor/composer: %q", names)
	}
}

func TestArchiveDownloader_InstallUnwrapsSingleDirNextToMetadataAndKeepsNestedFiles(t *testing.T) {
	for _, merge := range []bool{false, true} {
		t.Run(map[bool]string{false: "rename as one", true: "merge into non-empty target"}[merge], func(t *testing.T) {
			root := t.TempDir()
			path := root + "/target"
			if merge {
				if err := os.MkdirAll(path+"/vendor", 0o755); err != nil {
					t.Fatal(err)
				}
				writeFile(t, path+"/vendor/keep", []byte("keep"), 0o644)
			}

			extracted := root + "/extracted"
			for _, entry := range []string{"pkg/composer.json", "pkg/.DS_Store", "pkg/sub/Thumbs.db", "pkg/sub/._foo", "Thumbs.db", "._pkg", "__MACOSX/pkg/._composer.json"} {
				if err := os.MkdirAll(filepath.Dir(extracted+"/"+entry), 0o755); err != nil {
					t.Fatal(err)
				}
				writeFile(t, extracted+"/"+entry, nil, 0o644)
			}

			d := newArchiveForURLs(t)
			if err := d.moveIntoPlace(distPackage("https://example.org/foo.zip", "zip"), extracted, path, true); err != nil {
				t.Fatal(err)
			}

			for _, file := range []string{"composer.json", ".DS_Store", "sub/Thumbs.db", "sub/._foo"} {
				if !php.FileExists(path + "/" + file) {
					t.Errorf("%s is missing", file)
				}
			}
			for _, file := range []string{"pkg", "Thumbs.db", "._pkg", "__MACOSX"} {
				if php.FileExists(path + "/" + file) {
					t.Errorf("%s was moved into place", file)
				}
			}
		})
	}
}

func TestArchiveDownloader_InstallRefusesSymlinkedDirectories(t *testing.T) {
	for name, merge := range map[string]bool{"single top-level symlink": false, "nested symlink merged into existing dir": true} {
		t.Run(name, func(t *testing.T) {
			testDir := t.TempDir()
			path := testDir + "/target"
			outsideDir := testDir + "/outside"
			if err := os.MkdirAll(outsideDir+"/sub", 0o777); err != nil {
				t.Fatal(err)
			}
			writeFile(t, outsideDir+"/sub/file", []byte("foo"), 0o644)
			extracted := testDir + "/extracted"
			if merge {
				for _, dir := range []string{path + "/sub", extracted + "/pkg"} {
					if err := os.MkdirAll(dir, 0o777); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(outsideDir+"/sub", extracted+"/pkg/sub"); err != nil {
					t.Skip("symlinks are not supported:", err)
				}
			} else {
				if err := os.MkdirAll(extracted, 0o777); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outsideDir, extracted+"/pkg"); err != nil {
					t.Skip("symlinks are not supported:", err)
				}
			}

			d := newArchiveForURLs(t)
			err := d.moveIntoPlace(distPackage("https://example.org/foo.zip", "zip"), extracted, path, true)
			if _, ok := errors.AsType[*util.RuntimeError](err); !ok {
				t.Fatalf("expected a RuntimeException, got %v", err)
			}
			if php.IsLink(path) {
				t.Error("the package dir is a symlink")
			}
			if !php.FileExists(outsideDir + "/sub/file") {
				t.Error("the file outside of the package was moved")
			}
		})
	}
}

// The store's extraction refuses a single top-level symlink as install()
// does once extracted.
func TestArchiveDownloader_TopLevelSymlinkExtractionError(t *testing.T) {
	d := newArchiveForURLs(t)
	p := distPackage("https://example.org/foo.zip", "zip")

	_, err := d.extractionError(p, "foo.zip", t.TempDir(), &archive.Error{Err: archive.ErrTopLevelSymlink, Format: archive.Zip, Entry: "pkg", Reason: "the archive's only top-level entry is a symlink"})
	if _, ok := errors.AsType[*util.RuntimeError](err); !ok || err.Error() != "Installing "+p.String()+" failed as its archive contains a single top-level symlink instead of a directory, invalid package." {
		t.Fatalf("got %v", err)
	}
}

func TestArchiveDownloader_StoreSecondInstallMakesNoRequest(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	shared := newStore(t)
	files := t.TempDir()

	first := newProject(t, t.TempDir(), projectOptions{store: shared, cacheDir: files})

	d, err := NewZipDownloader(first.deps)
	if err != nil {
		t.Fatal(err)
	}

	path, err := first.install(d, distPackage(srv.URL+"/a.zip", "zip"))
	if err != nil {
		t.Fatal(err)
	}

	checkTree(t, path)
	checkNoLeftovers(t, first.vendor)

	want := []string{
		"  - Downloading a/b (1.0.0)",
		"  - Installing a/b (1.0.0): Extracting archive",
	}
	if got := downloadLines(first.out); !slices.Equal(got, want) {
		t.Fatalf("output %q, want %q", got, want)
	}

	if size, ok := first.deps.Metadata.Get("a/b"); !ok || size != int64(len(githubZip())) {
		t.Fatalf("download metadata %v", size)
	}

	// another project (or worktree) on the same machine
	second := newProject(t, t.TempDir(), projectOptions{store: shared, cacheDir: files, verbosity: console.VerbosityVeryVerbose})

	d, err = NewZipDownloader(second.deps)
	if err != nil {
		t.Fatal(err)
	}

	path, err = second.install(d, distPackage(srv.URL+"/a.zip", "zip"))
	if err != nil {
		t.Fatal(err)
	}

	checkTree(t, path)
	checkNoLeftovers(t, second.vendor)

	if n := srv.requests("/a.zip"); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}

	want = []string{
		"  - Loading a/b (1.0.0) from cache",
		"  - Installing a/b (1.0.0): Extracting archive",
	}
	if got := downloadLines(second.out); !slices.Equal(got, want) {
		t.Fatalf("output %q, want %q", got, want)
	}
}

// installTwice installs a/b from srv in a first project, runs between,
// then installs it in a second project sharing the store and files cache,
// and returns the second project's output.
func installTwice(t *testing.T, srv *distServer, verbosity console.Verbosity, between func(shared *store.Store, files string)) []string {
	t.Helper()

	shared := newStore(t)
	files := t.TempDir()

	for i := range 2 {
		opts := projectOptions{store: shared, cacheDir: files}
		if i == 1 {
			between(shared, files)
			opts.verbosity = verbosity
		}

		pr := newProject(t, t.TempDir(), opts)

		d, err := NewZipDownloader(pr.deps)
		if err != nil {
			t.Fatal(err)
		}

		path, err := pr.install(d, distPackage(srv.URL+"/a.zip", "zip"))
		if err != nil {
			t.Fatal(err)
		}

		checkTree(t, path)
		checkNoLeftovers(t, pr.vendor)

		if i == 1 {
			return downloadLines(pr.out)
		}
	}

	return nil
}

// The files cache decides between "Loading from cache" and "Downloading",
// as in Composer: a release the store holds whose archive the cache lost
// (garbage collection, clear-cache) is downloaded again.
func TestArchiveDownloader_ArchiveGoneFromFilesCache(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})

	got := installTwice(t, srv, console.VerbosityVeryVerbose, func(_ *store.Store, files string) {
		if err := os.RemoveAll(files); err != nil {
			t.Fatal(err)
		}
	})

	want := []string{
		"  - Downloading a/b (1.0.0)",
		"  - Installing a/b (1.0.0): Extracting archive",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("output %q, want %q", got, want)
	}

	if n := srv.requests("/a.zip"); n != 2 {
		t.Fatalf("%d requests, want 2", n)
	}
}

// Store objects that went missing (or were modified and dropped) are
// restored from the cached archive: no request, Composer's cache hit
// output.
func TestArchiveDownloader_StoreHealedFromFilesCache(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})

	var shared *store.Store

	got := installTwice(t, srv, console.VerbosityVeryVerbose, func(s *store.Store, _ string) {
		shared = s

		if err := os.RemoveAll(filepath.Join(s.Root(), "files")); err != nil {
			t.Fatal(err)
		}

		if err := os.Mkdir(filepath.Join(s.Root(), "files"), 0o755); err != nil {
			t.Fatal(err)
		}
	})

	want := []string{
		"  - Loading a/b (1.0.0) from cache",
		"  - Installing a/b (1.0.0): Extracting archive",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("output %q, want %q", got, want)
	}

	if n := srv.requests("/a.zip"); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}

	if res, err := shared.Verify(); err != nil || res.Missing != 0 || res.Corrupt != 0 || res.Releases != 1 {
		t.Fatalf("store not healed: %+v, %v", res, err)
	}
}

// A warm files cache with an empty store (a first maestro run where
// Composer ran before, a pruned store) extracts the cached archive.
func TestArchiveDownloader_FilesCacheWithoutStore(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})

	got := installTwice(t, srv, console.VerbosityVeryVerbose, func(s *store.Store, _ string) {
		if _, err := s.Prune(0); err != nil {
			t.Fatal(err)
		}
	})

	want := []string{
		"  - Loading a/b (1.0.0) from cache",
		"  - Installing a/b (1.0.0): Extracting archive",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("output %q, want %q", got, want)
	}

	if n := srv.requests("/a.zip"); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

// -vvv prints the files cache's own lines, as Composer's copyFrom and
// copyTo do.
func TestArchiveDownloader_FilesCacheDebugLines(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	shared := newStore(t)
	files := t.TempDir()
	key := files + "/a/b/" + sha1Hex(srv.URL+"/a.zip") + ".zip"

	for i, want := range [][]string{
		{"  - Downloading a/b (1.0.0)", "Writing " + key + " into cache from @TMP@", "  - Installing a/b (1.0.0): Extracting archive"},
		{"Reading " + key + " from cache", "  - Loading a/b (1.0.0) from cache", "  - Installing a/b (1.0.0): Extracting archive"},
	} {
		pr := newProject(t, t.TempDir(), projectOptions{store: shared, cacheDir: files, verbosity: console.VerbosityDebug})

		d, err := NewZipDownloader(pr.deps)
		if err != nil {
			t.Fatal(err)
		}

		p := distPackage(srv.URL+"/a.zip", "zip")
		tmp := d.ownFileName(p)

		if _, err := pr.install(d, p); err != nil {
			t.Fatal(err)
		}

		var got []string

		for _, l := range downloadLines(pr.out) {
			if strings.HasPrefix(l, "Writing ") || strings.HasPrefix(l, "Reading ") || strings.HasPrefix(l, "  - ") {
				got = append(got, strings.ReplaceAll(l, tmp, "@TMP@"))
			}
		}

		if !slices.Equal(got, want) {
			t.Fatalf("run %d: output %q, want %q", i+1, got, want)
		}
	}
}

// A corrupt cached archive that the store needs is reported as Composer
// reports it (an extraction failure), and dropped from the cache so that
// the next run downloads it again.
func TestArchiveDownloader_CorruptCachedArchive(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	shared := newStore(t)
	files := t.TempDir()

	pr := newProject(t, t.TempDir(), projectOptions{store: shared, cacheDir: files})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := pr.install(d, distPackage(srv.URL+"/a.zip", "zip")); err != nil {
		t.Fatal(err)
	}

	key := files + "/a/b/" + sha1Hex(srv.URL+"/a.zip") + ".zip"

	if err := os.WriteFile(key, []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(filepath.Join(shared.Root(), "files")); err != nil {
		t.Fatal(err)
	}

	pr = newProject(t, t.TempDir(), projectOptions{store: shared, cacheDir: files})

	if d, err = NewZipDownloader(pr.deps); err != nil {
		t.Fatal(err)
	}

	_, err = pr.install(d, distPackage(srv.URL+"/a.zip", "zip"))
	mustContain(t, err, "is not a zip archive.")

	if _, err := os.Stat(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt archive kept in the cache: %v", err)
	}

	checkNoLeftovers(t, pr.vendor)
}

func TestArchiveDownloader_StoreNotUsedWithoutFilesCache(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	shared := newStore(t)

	for range 2 {
		pr := newProject(t, t.TempDir(), projectOptions{store: shared, noCache: true})

		d, err := NewZipDownloader(pr.deps)
		if err != nil {
			t.Fatal(err)
		}

		path, err := pr.install(d, distPackage(srv.URL+"/a.zip", "zip"))
		if err != nil {
			t.Fatal(err)
		}

		checkTree(t, path)
		checkNoLeftovers(t, pr.vendor)
	}

	if n := srv.requests("/a.zip"); n != 2 {
		t.Fatalf("%d requests, want 2", n)
	}

	if st, err := shared.Stats(); err != nil || st.Releases != 0 {
		t.Fatalf("the shared store was written: %+v, %v", st, err)
	}
}

func TestArchiveDownloader_StoreReadOnlyCache(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	shared := newStore(t)

	pr := newProject(t, t.TempDir(), projectOptions{store: shared, readOnly: true})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	path, err := pr.install(d, distPackage(srv.URL+"/a.zip", "zip"))
	if err != nil {
		t.Fatal(err)
	}

	checkTree(t, path)

	if st, err := shared.Stats(); err != nil || st.Releases != 0 {
		t.Fatalf("a read-only cache wrote the shared store: %+v, %v", st, err)
	}
}

func TestArchiveDownloader_ShasumMismatch(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	p := distPackage(srv.URL+"/a.zip", "zip")
	p.SetDistSha1Checksum(pkg.Str("0000000000000000000000000000000000000000"))

	_, err = pr.install(d, p)
	if !phperr.InstanceOf(err, "UnexpectedValueException") {
		t.Fatalf("expected UnexpectedValueException, got %v", err)
	}

	if want := "The checksum verification of the file failed (downloaded from " + srv.URL + "/a.zip)"; err.Error() != want {
		t.Fatalf("error %q, want %q", err, want)
	}

	// a checksum failure is not retried
	if n := srv.requests("/a.zip"); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

func TestArchiveDownloader_ShasumMatch(t *testing.T) {
	data := githubZip()
	srv := newDistServer(t, map[string][]byte{"/a.zip": data})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	tmp := filepath.Join(t.TempDir(), "a.zip")
	writeFile(t, tmp, data, 0o644)

	sum, err := php.Sha1File(tmp)
	if err != nil {
		t.Fatal(err)
	}

	p := distPackage(srv.URL+"/a.zip", "zip")
	p.SetDistSha1Checksum(pkg.Str(sum))

	path, err := pr.install(d, p)
	if err != nil {
		t.Fatal(err)
	}

	checkTree(t, path)
}

func TestArchiveDownloader_RetriesAndReports404(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	_, err = pr.install(d, distPackage(srv.URL+"/missing.zip", "zip"))
	if _, ok := errors.AsType[*util.TransportError](err); !ok {
		t.Fatalf("expected TransportException, got %v", err)
	}

	// a 404 is not retried
	if n := srv.requests("/missing.zip"); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

func TestArchiveDownloader_MirrorFallback(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/b.zip": githubZip()})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	d.retryDelay, d.nextURLDelay = 0, 0

	p := distPackage(srv.URL+"/a.zip", "zip")
	p.SetDistMirrors(php.ListOf(php.ArrayOf("url", srv.URL+"/b.zip", "preferred", false)))

	path, err := pr.install(d, p)
	if err != nil {
		t.Fatal(err)
	}

	checkTree(t, path)

	if !strings.Contains(php.NormalizeEOL(pr.out.Output()), "    Failed downloading a/b, trying the next URL (404: ") {
		t.Fatalf("output %q", php.NormalizeEOL(pr.out.Output()))
	}
}

// ZipDownloaderTest::testTruncatedDownloadIsRetried: a truncated zip is
// downloaded again, and only what validates ends up in the cache.
func TestZipDownloader_TruncatedDownloadIsRetried(t *testing.T) {
	validZip := githubZip()
	attempts, copies := 0, 0

	h := &fakeHTTP{copy: func(_, to string) (*http.Response, error) {
		attempts++
		data := validZip
		if attempts == 1 {
			data = validZip[:400]
		}
		writeFile(t, to, data, 0o644)

		return http.NewResponse("https://example.org/test-pkg.zip", 200, nil, ""), nil
	}}
	cache := &fakeCache{t: t, copyTo: func(string, string) bool { return false }, copyFrom: func(_, source string) bool {
		copies++
		if got, _ := os.ReadFile(source); !slices.Equal(got, validZip) {
			t.Errorf("cached %q, want the valid archive", got)
		}

		return true
	}}

	out := bufferIO(t, console.VerbosityNormal)

	d, err := NewZipDownloader(Deps{IO: out, Config: getConfig(t, "vendor-dir", t.TempDir()+"/vendor"), HTTPDownloader: h, Cache: cache, Process: asyncProcess()})
	if err != nil {
		t.Fatal(err)
	}

	d.retryDelay = 0

	p := getPackage("test/pkg", "1.0.0.0", "1.0.0")
	p.SetDistType(pkg.Str("zip"))
	p.SetDistURL(pkg.Str("https://example.org/test-pkg.zip"))

	if err := await(d.Download(p, t.TempDir()+"/pkg", nil)); err != nil {
		t.Fatal(err)
	}

	if attempts != 2 {
		t.Fatalf("%d attempts, want 2", attempts)
	}
	if copies != 1 {
		t.Fatalf("%d cache writes, want 1", copies)
	}

	want := regexp.MustCompile(`^  - Downloading test/pkg \(1\.0\.0\)\n    <warning>The downloaded archive for test/pkg is truncated or corrupt, [^\n]*, retrying</warning>\n  - Downloading test/pkg \(1\.0\.0\)\n$`)
	if got := php.NormalizeEOL(out.Output()); !want.MatchString(got) {
		t.Fatalf("output %q, want %s", got, want)
	}
}

// ZipDownloaderTest::testTruncatedDownloadFailsAfterRetries.
func TestZipDownloader_TruncatedDownloadFailsAfterRetries(t *testing.T) {
	validZip := githubZip()
	attempts := 0

	h := &fakeHTTP{copy: func(_, to string) (*http.Response, error) {
		attempts++
		writeFile(t, to, validZip[:400], 0o644)

		return http.NewResponse("https://example.org/test-pkg.zip", 200, nil, ""), nil
	}}

	d, err := NewZipDownloader(Deps{IO: nullIO(), Config: getConfig(t, "vendor-dir", t.TempDir()+"/vendor"), HTTPDownloader: h, Process: asyncProcess()})
	if err != nil {
		t.Fatal(err)
	}

	d.retryDelay = 0

	p := getPackage("test/pkg", "1.0.0.0", "1.0.0")
	p.SetDistType(pkg.Str("zip"))
	p.SetDistURL(pkg.Str("https://example.org/test-pkg.zip"))

	err = await(d.Download(p, t.TempDir()+"/pkg", nil))
	if _, ok := errors.AsType[*util.TransportError](err); !ok {
		t.Fatalf("expected TransportException, got %v", err)
	}
	mustContain(t, err, "The downloaded archive for test/pkg is truncated or corrupt")

	if attempts != 4 {
		t.Fatalf("%d attempts, want 4", attempts)
	}
}

// ZipDownloaderTest::testErrorMessages: a file that is not a zip.
func TestZipDownloader_ErrorMessages(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": []byte("<?php not a zip\n")})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	p := distPackage(srv.URL+"/a.zip", "zip")

	path, err := pr.install(d, p)
	mustContain(t, err, "is truncated or corrupt, zip end of central directory not found")

	if php.IsFile(path) {
		t.Fatal("the failed install left its archive")
	}

	checkNoLeftovers(t, pr.vendor)
}

// ZipDownloaderTest::testSystemUnzipOnlyFailed: unzip's own failure (a zip
// bomb, which Composer reports without falling back).
func TestZipDownloader_SystemUnzipOnlyFailed(t *testing.T) {
	var bomb []byte

	for _, c := range archivetest.ZipCorpus() {
		if c.Name == "overlap" {
			bomb = c.Data
		}
	}

	srv := newDistServer(t, map[string][]byte{"/a.zip": bomb})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	_, err = pr.install(d, distPackage(srv.URL+"/a.zip", "zip"))
	mustContain(t, err, "Failed to extract a/b: (12) "+unzipPath())
	mustContain(t, err, "zip bomb")
}

// ZipDownloaderTest::testNonWindowsFallbackFailed: a corrupt archive.
func TestZipDownloader_CorruptArchiveFailed(t *testing.T) {
	var bad []byte

	for _, c := range archivetest.ZipCorpus() {
		if c.Name == "corrupt-data" {
			bad = c.Data
		}
	}

	srv := newDistServer(t, map[string][]byte{"/a.zip": bad})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	_, err = pr.install(d, distPackage(srv.URL+"/a.zip", "zip"))
	mustContain(t, err, "Failed to extract a/b: ")
}

// XzDownloaderTest::testErrorMessages.
func TestXzDownloader_ErrorMessages(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.tar.xz": []byte("<?php not an archive\n")})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewXzDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	_, err = pr.install(d, distPackage(srv.URL+"/a.tar.xz", "xz"))
	if !phperr.InstanceOf(err, "RuntimeException") {
		t.Fatalf("expected RuntimeException, got %v", err)
	}

	if !regexp.MustCompile(`(?i)(File format not recognized|Unrecognized archive format)`).MatchString(err.Error()) {
		t.Fatalf("unexpected error %q", err)
	}

	mustContain(t, err, "Failed to execute tar -xJf ")
}

func tarball() []byte {
	return archivetest.Tar(tar.FormatPAX, false,
		archivetest.TDir("pkg/", 0o755),
		archivetest.TFile("pkg/composer.json", 0o644, `{"name":"a/b"}`),
		archivetest.TDir("pkg/bin/", 0o755),
		archivetest.TFile("pkg/bin/tool", 0o755, "#!/usr/bin/env php\n"),
	)
}

func TestArchiveDownloader_TarXzGzip(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{
		"/a.tar.gz": archivetest.Gzip(tarball()),
		"/a.tar.xz": archivetest.Xz(tarball()),
		"/tool.gz":  archivetest.Gzip([]byte("#!/bin/sh\n")),
	})

	for _, c := range []struct {
		url  string
		typ  string
		ctor func(Deps) (*ArchiveDownloader, error)
	}{
		{"/a.tar.gz", "tar", NewTarDownloader},
		{"/a.tar.xz", "xz", NewXzDownloader},
	} {
		pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

		d, err := c.ctor(pr.deps)
		if err != nil {
			t.Fatal(err)
		}

		path, err := pr.install(d, distPackage(srv.URL+c.url, c.typ))
		if err != nil {
			t.Fatalf("%s: %v", c.typ, err)
		}

		checkTree(t, path)
		checkNoLeftovers(t, pr.vendor)
	}

	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewGzipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	path, err := pr.install(d, distPackage(srv.URL+"/tool.gz", "gzip"))
	if err != nil {
		t.Fatal(err)
	}

	if data, err := os.ReadFile(path + "/tool"); err != nil || string(data) != "#!/bin/sh\n" {
		t.Fatalf("tool: %q, %v", data, err)
	}
}

func TestTarDownloader_PharDataExtensionCheck(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/download.zip": tarball(), "/download.phar": tarball()})

	for _, c := range []struct{ url, want string }{
		{"/download.zip", `phar zip error: phar "`},
		{"/download.phar", `Cannot create phar '`},
	} {
		pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

		d, err := NewTarDownloader(pr.deps)
		if err != nil {
			t.Fatal(err)
		}

		_, err = pr.install(d, distPackage(srv.URL+c.url, "tar"))
		mustContain(t, err, c.want)
	}

	for _, c := range []struct {
		file string
		ok   bool
	}{
		{"/v/composer/tmp-abc.tar", true},
		{"/v/composer/tmp-abc.3", true},
		{"/v/composer/tmp-abc.Phar", true},
		{"/x.zip/composer/tmp-abc.tar", true},
		{"/v/composer/tmp-abc.xzip", false},
		{"/v/composer/tmp-abc.pharx", false},
		{"/a.phar.d/composer/tmp-abc.tar", false},
	} {
		if err := pharDataCheck(c.file); (err == nil) != c.ok {
			t.Errorf("pharDataCheck(%q) = %v", c.file, err)
		}
	}
}

func TestArchiveDownloader_InstallWithoutDownload(t *testing.T) {
	// a plugin placed the archive itself, then calls install()
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	p := distPackage("http://example.invalid/a.zip", "zip")

	file := d.ownFileName(p)
	if err := os.MkdirAll(filepath.Dir(file), 0o777); err != nil {
		t.Fatal(err)
	}

	writeFile(t, file, githubZip(), 0o644)

	path := pr.vendor + "/a/b"
	if err := await(d.Install(p, path)); err != nil {
		t.Fatal(err)
	}

	checkTree(t, path)

	if php.FileExists(file) {
		t.Fatal("the archive was left behind")
	}
}

func TestArchiveDownloader_MergesIntoExistingDirectory(t *testing.T) {
	// create-project in the current directory: path contains the vendor
	// dir and is not emptied, the package is merged into it
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	root := t.TempDir()
	pr := newProject(t, root, projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, root+"/keep.txt", []byte("keep"), 0o644)

	p := distPackage(srv.URL+"/a.zip", "zip")

	promise, err := d.Download(p, root, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := pr.loop.Wait([]http.Waitable{promise}, nil); err != nil {
		t.Fatal(err)
	}

	if err := await(d.Install(p, root)); err != nil {
		t.Fatal(err)
	}

	checkTree(t, root)

	if !php.FileExists(root + "/keep.txt") {
		t.Fatal("the existing file was removed")
	}
}

func TestArchiveDownloader_LocalChanges(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	p := distPackage(srv.URL+"/a.zip", "zip")

	path, err := pr.install(d, p)
	if err != nil {
		t.Fatal(err)
	}

	if changes, err := d.LocalChanges(p, path); err != nil || changes.Valid {
		t.Fatalf("unchanged package reported %v, %v", changes, err)
	}

	writeFile(t, path+"/composer.json", []byte("{}"), 0o644)

	changes, err := d.LocalChanges(p, path)
	if err != nil || !changes.Valid || !strings.Contains(changes.S, "composer.json") {
		t.Fatalf("changes %v, %v", changes, err)
	}

	if php.IsDir(path + "_compare") {
		t.Fatal("the comparison directory was left behind")
	}
}

func TestArchiveDownloader_UpdateAndRemove(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/a.zip": githubZip()})
	pr := newProject(t, t.TempDir(), projectOptions{store: newStore(t)})

	d, err := NewZipDownloader(pr.deps)
	if err != nil {
		t.Fatal(err)
	}

	initial := distPackage(srv.URL+"/a.zip", "zip")

	path, err := pr.install(d, initial)
	if err != nil {
		t.Fatal(err)
	}

	target := getPackage("a/b", "1.1.0.0", "1.1.0")
	target.SetDistType(pkg.Str("zip"))
	target.SetDistURL(pkg.Str(srv.URL + "/a.zip"))
	target.SetDistReference(pkg.Str("def456"))

	promise, err := d.Download(target, path, initial)
	if err != nil {
		t.Fatal(err)
	}

	if err := pr.loop.Wait([]http.Waitable{promise}, nil); err != nil {
		t.Fatal(err)
	}

	if err := await(d.Update(initial, target, path)); err != nil {
		t.Fatal(err)
	}

	checkTree(t, path)

	if err := await(d.Remove(target, path)); err != nil {
		t.Fatal(err)
	}

	if php.FileExists(path) {
		t.Fatal("the package was not removed")
	}

	if !strings.Contains(php.NormalizeEOL(pr.out.Output()), "  - Upgrading a/b (1.0.0 => 1.1.0): Extracting archive\n") {
		t.Fatalf("output %q", php.NormalizeEOL(pr.out.Output()))
	}

	if !strings.Contains(php.NormalizeEOL(pr.out.Output()), "  - Removing a/b (1.1.0)\n") {
		t.Fatalf("output %q", php.NormalizeEOL(pr.out.Output()))
	}
}

func TestFileDownloader_FilesCache(t *testing.T) {
	srv := newDistServer(t, map[string][]byte{"/tool.phar": []byte("phar")})
	root := t.TempDir()

	for i := range 2 {
		pr := newProject(t, root, projectOptions{verbosity: console.VerbosityVeryVerbose})

		d, err := NewFileDownloader(pr.deps)
		if err != nil {
			t.Fatal(err)
		}

		p := distPackage(srv.URL+"/tool.phar", "file")

		path, err := pr.install(d, p)
		if err != nil {
			t.Fatal(err)
		}

		if data, err := os.ReadFile(path + "/tool.phar"); err != nil || string(data) != "phar" {
			t.Fatalf("tool.phar: %q, %v", data, err)
		}

		verb := "Downloading"
		if i == 1 {
			verb = "Loading"
		}

		if !strings.HasPrefix(php.NormalizeEOL(pr.out.Output()), "  - "+verb+" a/b") {
			t.Fatalf("run %d output %q", i, php.NormalizeEOL(pr.out.Output()))
		}
	}

	if n := srv.requests("/tool.phar"); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

// new \PharData() on a tar.bz2 (tar.gz) when the PHP running Composer
// lacks bz2 (zlib): the UnexpectedValueException ext/phar throws, before
// anything is extracted.
func TestTarDownloader_PharDataNeedsCompressionExtension(t *testing.T) {
	dir := t.TempDir()

	for _, c := range []struct {
		name, ext string
		data      []byte
		want      string
	}{
		{"tmp-a.bz2", "bz2", []byte("BZh91AY&SY"), `unable to decompress bzipped phar archive "` + filepath.Join(dir, "tmp-a.bz2") + `" to temporary file, enable bz2 extension in php.ini`},
		{"tmp-b.gz", "zlib", []byte{0x1f, 0x8b, 8, 0}, `unable to decompress gzipped phar archive "` + filepath.Join(dir, "tmp-b.gz") + `" to temporary file, enable zlib extension in php.ini`},
	} {
		file := filepath.Join(dir, c.name)
		if err := os.WriteFile(file, c.data, 0o644); err != nil {
			t.Fatal(err)
		}

		err := pharCompressionCheck(file, func(name string) bool { return name != c.ext })
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %s", c.name, err, c.want)
		}

		if !phperr.InstanceOf(err, "UnexpectedValueException") {
			t.Errorf("%s: %T, want an UnexpectedValueException", c.name, err)
		}

		if err := pharCompressionCheck(file, func(string) bool { return true }); err != nil {
			t.Errorf("%s with the extension: %v", c.name, err)
		}
	}
}

// The files of every package type PluginInstaller installs are the
// package's own (deliberate deviation 1): a plugin rewriting them must
// not change the store's copy. Other packages share the store's.
func TestFileDownloader_ImportOptionsUnshareThePluginTypes(t *testing.T) {
	d := &FileDownloader{}
	for typ, unshared := range map[string]bool{
		pkg.LibraryType: false, pkg.MetapackageType: false, "symfony-bundle": false,
		pkg.PluginType: true, pkg.InstallerType: true,
	} {
		p := pkg.NewPackage("a/a", "1.0.0.0", "1.0.0")
		p.SetType(typ)
		if got := d.importOptions(p).Unshared; got != unshared {
			t.Errorf("a %s package: unshared = %v, want %v", typ, got, unshared)
		}
	}
}
