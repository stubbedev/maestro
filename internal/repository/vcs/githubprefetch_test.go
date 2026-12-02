package vcs

import (
	"slices"
	"testing"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util/http"
	"github.com/stubbedev/maestro/internal/util/http/httpmock"
	"github.com/stubbedev/maestro/internal/util/processmock"
)

// recordingDownloader records the requests prefetched and made, each as
// its URL and options.
type recordingDownloader struct {
	*httpmock.Downloader
	prefetched, got []string
}

func requestKey(url string, options *php.Array) string {
	if options == nil {
		options = php.NewArray()
	}
	encoded, _ := php.JSONEncode(options, 0)

	return url + " " + encoded
}

func (d *recordingDownloader) Prefetch(url string, options *php.Array) {
	d.prefetched = append(d.prefetched, requestKey(url, options))
}

func (d *recordingDownloader) Get(url string, options *php.Array) (*http.Response, error) {
	d.got = append(d.got, requestKey(url, options))

	return d.Downloader.Get(url, options)
}

// Once the repository data is known, the driver prefetches the requests
// reading the repository makes next, each exactly as it is made later.
func TestGitHubDriver_PrefetchesTheRequestsReadingTheRepositoryMakes(t *testing.T) {
	t.Parallel()

	mock := httpmock.New()
	mock.Expects([]httpmock.Expectation{
		{URL: ghTestAPIURL, Body: `{"default_branch": "main", "owner": {"login": "composer"}, "name": "packagist"}`},
		{URL: ghTestAPIURL + "/contents/composer.json?ref=main", Body: `{"encoding":"base64","content":"` + b64(`{"name": "composer/packagist"}`) + `"}`},
		{URL: ghTestAPIURL + "/commits/main", Body: `{"commit": {"committer":{ "date": "2012-09-10"}}}`},
		{URL: ghTestAPIURL + "/tags?per_page=100", Body: `[{"name": "v1.0.0", "commit": {"sha": "TAGSHA"}}]`},
		{URL: ghTestAPIURL + "/git/refs/heads?per_page=100", Body: `[{"ref": "refs/heads/main", "object": {"sha": "MAINSHA"}}]`},
		{URL: ghTestAPIURL + "/contents/.github/FUNDING.yml", Status: 404},
		{URL: "https://api.github.com/repos/composer/.github/contents/FUNDING.yml", Status: 404},
	}, false, nil)
	recorder := &recordingDownloader{Downloader: mock}

	driver := NewGitHubDriver(php.ArrayOf("url", ghTestURL), deps(newTestIO(), newConfig(t, t.TempDir()), recorder, processmock.New()))
	noErr(t, driver.Initialize())
	if len(recorder.prefetched) == 0 {
		t.Fatal("nothing was prefetched")
	}
	root, err := driver.RootIdentifier()
	noErr(t, err)
	_, err = driver.ComposerInformation(root)
	noErr(t, err)
	_, err = driver.Tags()
	noErr(t, err)
	_, err = driver.Branches()
	noErr(t, err)

	for _, p := range recorder.prefetched {
		if !slices.Contains(recorder.got, p) {
			t.Errorf("prefetched %s, which is never requested; requested:\n%v", p, recorder.got)
		}
	}
	for _, g := range recorder.got[1:] {
		if !slices.Contains(recorder.prefetched, g) {
			t.Errorf("requested %s after the repository data without prefetching it", g)
		}
	}
}
