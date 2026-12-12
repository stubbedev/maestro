// Ports tests/Composer/Test/Downloader/SvnDownloaderTest.php.

package vcs

import (
	"testing"

	mio "github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/processmock"
)

func svnPackage(version, reference string) *pkg.CompletePackage {
	p := sourcePackage(version+".0", version, reference, "https://example.com/svn/package")
	p.SetSourceType(pkg.Str("svn"))

	return p
}

// strictSvnDownloader is an SvnDownloader expecting no command.
func strictSvnDownloader(t *testing.T) *SvnDownloader {
	t.Helper()

	process := processmock.New()
	process.Expects(nil, true, nil)

	return svnDownloader(t, mio.NewNullIO(), process)
}

func TestSvnDownloader_InstallRejectsReferenceStartingWithDash(t *testing.T) {
	_, err := strictSvnDownloader(t).Install(svnPackage("1.0.0", "--config-dir=/tmp/foo"), t.TempDir())
	wantError[*util.RuntimeError](t, err, "Invalid source reference detected. Reference must not start with a -, given: --config-dir=/tmp/foo")
}

func TestSvnDownloader_UpdateRejectsReferenceStartingWithDash(t *testing.T) {
	_, err := strictSvnDownloader(t).Update(svnPackage("1.0.0", "/tags/1.0.0/@1"), svnPackage("1.0.1", "--config-dir=/tmp/foo"), gitDir(t, ".svn"))
	wantError[*util.RuntimeError](t, err, "Invalid source reference detected. Reference must not start with a -, given: --config-dir=/tmp/foo")
}
