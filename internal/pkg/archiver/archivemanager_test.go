package archiver_test

import (
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stubbedev/maestro/internal/downloader"
	mio "github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/pkg/archiver"
	"github.com/stubbedev/maestro/internal/resolver/operation"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/http"
)

// Ports tests/Composer/Test/Package/Archiver/ArchiveManagerTest.php.
//
// Composer's test builds the managers with its Factory and downloads the
// package with the real GitDownloader. Here the DownloadManager is real,
// with a "git" downloader that clones the source URL, and the loop waits
// for each promise.

// syncLoop is SyncHelper::await for promises that settle on their own.
type syncLoop struct{}

func (syncLoop) Await(promise http.Waitable, err error) error {
	if err != nil || promise == nil {
		return err
	}

	<-promise.Done()

	return promise.Err()
}

// cloneDownloader installs a git source by cloning it.
type cloneDownloader struct{}

func (cloneDownloader) InstallationSource() pkg.InstallationSource { return pkg.FromSource }
func (cloneDownloader) PHPClass() string                           { return "Mock_DownloaderInterface" }

func (cloneDownloader) Download(pkg.PackageInterface, string, pkg.PackageInterface) (*downloader.Promise, error) {
	return util.Resolved(""), nil
}

func (cloneDownloader) Prepare(operation.Type, pkg.PackageInterface, string, pkg.PackageInterface) (*downloader.Promise, error) {
	return util.Resolved(""), nil
}

func (cloneDownloader) Install(p pkg.PackageInterface, path string) (*downloader.Promise, error) {
	out, err := exec.Command("git", "clone", "-q", "-b", p.SourceReference().S, p.SourceURL().S, path).CombinedOutput()
	if err != nil {
		return nil, &util.RuntimeError{Message: string(out)}
	}

	return util.Resolved(""), nil
}

func (cloneDownloader) Update(pkg.PackageInterface, pkg.PackageInterface, string) (*downloader.Promise, error) {
	return util.Resolved(""), nil
}

func (cloneDownloader) Remove(pkg.PackageInterface, string) (*downloader.Promise, error) {
	return util.Resolved(""), nil
}

func (cloneDownloader) Cleanup(operation.Type, pkg.PackageInterface, string, pkg.PackageInterface) (*downloader.Promise, error) {
	return util.Resolved(""), nil
}

// newArchiveManager is the test's setUp: the manager Factory::
// createArchiveManager builds, and the test directory.
func newArchiveManager(t *testing.T) (*archiver.ArchiveManager, string) {
	t.Helper()

	dm := downloader.NewDownloadManager(mio.NewNullIO(), false, util.NewFilesystem(nil))
	dm.SetDownloader("git", cloneDownloader{})

	m := archiver.NewArchiveManager(dm.Sync(), syncLoop{})
	m.AddArchiver(archiver.NewZipArchiver())
	m.AddArchiver(archiver.NewPharArchiver())

	return m, util.Realpath(t.TempDir())
}

// setupPackage is ArchiverTestCase::setupPackage.
func setupPackage(testDir string) *pkg.CompletePackage {
	p := pkg.NewCompletePackage("archivertest/archivertest", "master", "master")
	p.SetSourceURL(pkg.Str(util.Realpath(testDir)))
	p.SetSourceReference(pkg.Str("master"))
	p.SetSourceType(pkg.Str("git"))

	return p
}

// setupGitRepo creates the local git repository the tests archive.
func setupGitRepo(t *testing.T, testDir string) {
	t.Helper()

	if err := os.WriteFile(testDir+"/composer.json", []byte(`{"name":"faker/faker", "description": "description", "license": "MIT"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", "-c", `git init -q && git checkout -q -b master && git config user.email "you@example.com" && `+
		`git config commit.gpgsign false && git config user.name "Your Name" && git add composer.json && git commit -m "commit composer.json" -q`)
	cmd.Dir = testDir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+t.TempDir())

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}
}

func skipIfNotExecutable(t *testing.T, name string) {
	t.Helper()

	if _, err := exec.LookPath(name); err != nil {
		t.Skip(name + " is not executable")
	}
}

func TestArchiveManager_UnknownFormat(t *testing.T) {
	m, testDir := newArchiveManager(t)

	_, err := m.Archive(setupPackage(testDir), "__unknown_format__", testDir+"/composer_archiver_tests", pkg.NullString{}, false)
	if _, ok := err.(*util.RuntimeError); !ok { //nolint:errorlint // the exception class
		t.Fatalf("error %v, want a RuntimeException", err)
	}
}

func TestArchiveManager_ArchiveTar(t *testing.T) {
	skipIfNotExecutable(t, "git")

	m, testDir := newArchiveManager(t)
	setupGitRepo(t, testDir)

	p := setupPackage(testDir)
	targetDir := testDir + "/composer_archiver_tests"

	if _, err := m.Archive(p, "tar", targetDir, pkg.NullString{}, false); err != nil {
		t.Fatal(err)
	}

	target := targetDir + "/" + m.PackageFilename(p) + ".tar"
	if _, err := os.Stat(target); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(os.TempDir() + "/composer_archiver/" + m.PackageFilename(p)); err == nil {
		t.Fatal("the temporary path exists")
	}
}

func TestArchiveManager_ArchiveCustomFileName(t *testing.T) {
	skipIfNotExecutable(t, "git")

	m, testDir := newArchiveManager(t)
	setupGitRepo(t, testDir)

	p := setupPackage(testDir)
	targetDir := testDir + "/composer_archiver_tests"

	if _, err := m.Archive(p, "tar", targetDir, pkg.Str("testArchiveName"), false); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(targetDir + "/testArchiveName.tar"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(os.TempDir() + "/composer_archiver/" + m.PackageFilename(p)); err == nil {
		t.Fatal("the temporary path exists")
	}
}

func TestArchiveManager_GetPackageFilenameParts(t *testing.T) {
	m, testDir := newArchiveManager(t)

	want := []archiver.FilenamePart{
		{Key: "base", Value: "archivertest-archivertest"},
		{Key: "version", Value: "master"},
		{Key: "source_reference", Value: "4f26ae"},
	}

	got := m.PackageFilenameParts(setupPackage(testDir))
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestArchiveManager_GetPackageFilename(t *testing.T) {
	m, testDir := newArchiveManager(t)

	if got := m.PackageFilename(setupPackage(testDir)); got != "archivertest-archivertest-master-4f26ae" {
		t.Fatalf("got %q", got)
	}
}

// fakeDownloads is createManagerWithFakeDownloads's DownloadManager mock:
// it records each download path and writes a file there.
type fakeDownloads struct {
	t           *testing.T
	sourcePaths []string
}

func (d *fakeDownloads) Download(_ pkg.PackageInterface, path string, _ pkg.PackageInterface) (http.Waitable, error) {
	d.sourcePaths = append(d.sourcePaths, path)
	if err := os.WriteFile(path+"/file.txt", []byte("content"), 0o644); err != nil {
		d.t.Fatal(err)
	}

	return util.Resolved(""), nil
}

func (*fakeDownloads) Install(pkg.PackageInterface, string) (http.Waitable, error) {
	return util.Resolved(""), nil
}

// noDownloads is a DownloadManager mock that expects never to be called.
type noDownloads struct{ t *testing.T }

func (d noDownloads) Download(pkg.PackageInterface, string, pkg.PackageInterface) (http.Waitable, error) {
	d.t.Fatal("download called")

	return nil, nil
}

func (d noDownloads) Install(pkg.PackageInterface, string) (http.Waitable, error) {
	d.t.Fatal("install called")

	return nil, nil
}

// failingArchiver is the ArchiverInterface mock that writes a partial
// archive and fails.
type failingArchiver struct{ tempTargets []string }

func (*failingArchiver) Supports(string, pkg.NullString) bool { return true }

func (a *failingArchiver) Archive(_, target, _ string, _ []string, _ bool) (string, error) {
	a.tempTargets = append(a.tempTargets, target)
	if err := os.WriteFile(target, []byte("partial"), 0o644); err != nil {
		return "", err
	}

	return "", &util.RuntimeError{Message: "Archiving failed"}
}

func newFactoryArchiveManager(dm archiver.DownloadManager) *archiver.ArchiveManager {
	m := archiver.NewArchiveManager(dm, syncLoop{})
	m.AddArchiver(archiver.NewZipArchiver())
	m.AddArchiver(archiver.NewPharArchiver())

	return m
}

func assertNotExists(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s exists (%v)", path, err)
	}
}

func TestArchiveManager_ArchiveWithoutOverwriteCleansUpDownloadedSources(t *testing.T) {
	testDir := util.Realpath(t.TempDir())
	targetDir := testDir + "/composer_archiver_tests"
	dm := &fakeDownloads{t: t}
	m := newFactoryArchiveManager(dm)
	m.SetOverwriteFiles(false)

	p := setupPackage(testDir)
	target := targetDir + "/" + m.PackageFilename(p) + ".tar"

	if err := util.EnsureDirectoryExists(targetDir); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(target, []byte("existing archive"), 0o644); err != nil {
		t.Fatal(err)
	}

	mtime := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(target, mtime, mtime); err != nil {
		t.Fatal(err)
	}

	result, err := m.Archive(p, "tar", targetDir, pkg.NullString{}, false)
	if err != nil {
		t.Fatal(err)
	}

	if util.Realpath(result) != util.Realpath(target) {
		t.Errorf("result %q, want %q", result, target)
	}

	if data, _ := os.ReadFile(target); string(data) != "existing archive" {
		t.Errorf("target content %q", data)
	}

	if fi, err := os.Stat(target); err != nil || !fi.ModTime().Equal(mtime) {
		t.Errorf("target mtime changed: %v, %v", fi, err)
	}

	if len(dm.sourcePaths) != 1 {
		t.Fatalf("source paths %q", dm.sourcePaths)
	}

	assertNotExists(t, dm.sourcePaths[0])
}

func TestArchiveManager_ArchiveWithoutOverwriteSkipsDownloadForExistingCustomFileName(t *testing.T) {
	testDir := util.Realpath(t.TempDir())
	targetDir := testDir + "/composer_archiver_tests"
	m := newFactoryArchiveManager(noDownloads{t})
	m.SetOverwriteFiles(false)

	target := targetDir + "/custom-name.tar"
	if err := util.EnsureDirectoryExists(targetDir); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(target, []byte("existing archive"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := m.Archive(setupPackage(testDir), "tar", targetDir, pkg.Str("custom-name"), false)
	if err != nil {
		t.Fatal(err)
	}

	if util.Realpath(result) != util.Realpath(target) {
		t.Errorf("result %q, want %q", result, target)
	}

	if data, _ := os.ReadFile(target); string(data) != "existing archive" {
		t.Errorf("target content %q", data)
	}
}

func TestArchiveManager_ArchiveFailureCleansUpDownloadedSourcesAndTempArchive(t *testing.T) {
	testDir := util.Realpath(t.TempDir())
	targetDir := testDir + "/composer_archiver_tests"
	dm := &fakeDownloads{t: t}
	failing := &failingArchiver{}
	m := archiver.NewArchiveManager(dm, syncLoop{})
	m.AddArchiver(failing)

	p := setupPackage(testDir)

	_, err := m.Archive(p, "tar", targetDir, pkg.NullString{}, false)

	var runtimeErr *util.RuntimeError
	if !errors.As(err, &runtimeErr) || runtimeErr.Message != "Archiving failed" {
		t.Fatalf("error %v, want the archiver's RuntimeException", err)
	}

	if len(dm.sourcePaths) != 1 {
		t.Fatalf("source paths %q", dm.sourcePaths)
	}

	assertNotExists(t, dm.sourcePaths[0])

	if len(failing.tempTargets) != 1 {
		t.Fatalf("temp targets %q", failing.tempTargets)
	}

	assertNotExists(t, failing.tempTargets[0])
	assertNotExists(t, targetDir+"/"+m.PackageFilename(p)+".tar")
}
