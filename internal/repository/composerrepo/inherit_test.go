package composerrepo

import (
	"testing"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/http"
	"github.com/stubbedev/maestro/internal/util/http/httpmock"
)

// requestRecorder records the URL of every request made through it: a
// request the mock refuses can pass unseen, as the repository takes its
// cached copy as fresh when a request fails.
type requestRecorder struct {
	*httpmock.Downloader
	requested []string
}

func (d *requestRecorder) Get(url string, options *php.Array) (*http.Response, error) {
	d.requested = append(d.requested, url)

	return d.Downloader.Get(url, options)
}

func (d *requestRecorder) Add(url string, options *php.Array) (*util.Promise[*http.Response], error) {
	d.requested = append(d.requested, url)

	return d.Downloader.Add(url, options)
}

// A repository of the same URL in a Composer instance built again reads
// the metadata the previous one found fresh from the cache, without a
// request, and knows what it found missing.
func TestComposerRepository_InheritsTheMetadataStateOfTheSameURL(t *testing.T) {
	cfg := createConfig(t)
	previous := loadedRepo(t, cfg, true)

	recorder := &requestRecorder{Downloader: mock(t)}
	repo := newRepo(t, php.ArrayOf("url", "https://example.org"), cfg, recorder)
	if !repo.InheritState(previous) {
		t.Fatal("the repository does not inherit the state of one of the same URL")
	}
	loadA(t, repo)
	if len(recorder.requested) != 0 {
		t.Errorf("requested %q", recorder.requested)
	}
	if _, ok := repo.packagesNotFoundCache["https://example.org/p2/b/b.json"]; !ok {
		t.Error("b/b is not known missing")
	}

	other := newRepo(t, php.ArrayOf("url", "https://example.com"), cfg, mock(t))
	if other.InheritState(previous) {
		t.Error("a repository of another URL inherits the state")
	}
}
