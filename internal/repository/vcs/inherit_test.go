package vcs

import (
	"slices"
	"testing"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg/dumper"
	"github.com/stubbedev/maestro/internal/util/http/httpmock"
)

func scannedGitHubRepository(t *testing.T, config *php.Array) *VcsRepository {
	t.Helper()

	http := httpmock.New()
	http.Expects(gitHubScanExpectations(), true, nil)
	r, err := NewVcsRepository(config, newTestIO(), newConfig(t, t.TempDir()).ForHTTP(), http, nil, Options{})
	noErr(t, err)
	_, err = r.Packages()
	noErr(t, err)
	assertHTTPComplete(t, http)

	return r
}

func dumpedPackages(t *testing.T, r *VcsRepository) []string {
	t.Helper()

	packages, err := r.Packages()
	noErr(t, err)
	dumped := make([]string, len(packages))
	for i, p := range packages {
		data, err := dumper.ArrayDumper{}.Dump(p)
		noErr(t, err)
		dumped[i], err = php.JSONEncode(data, 0)
		noErr(t, err)
	}

	return dumped
}

// A repository of the same configuration in a Composer instance built
// again has the packages, references and name the scan found, without a
// request.
func TestVcsRepository_InheritsTheScanOfTheSameRepository(t *testing.T) {
	t.Parallel()

	config := php.ArrayOf("url", gitHubScanURL, "type", "github")
	previous := scannedGitHubRepository(t, config)

	none := httpmock.New()
	none.Expects(nil, true, nil)
	r, err := NewVcsRepository(config, newTestIO(), newConfig(t, t.TempDir()).ForHTTP(), none, nil, Options{})
	noErr(t, err)
	if !r.InheritState(previous) {
		t.Fatal("the repository does not inherit the scan of one of the same configuration")
	}

	if got, want := dumpedPackages(t, r), dumpedPackages(t, previous); !slices.Equal(got, want) {
		t.Errorf("packages\n%q\nwant\n%q", got, want)
	}
	if !slices.Equal(r.EmptyReferences(), []string{gitHubScanSHA2}) {
		t.Errorf("empty references %q", r.EmptyReferences())
	}
	if name := r.RepoName(); name != "vcs repo (github "+gitHubScanURL+")" {
		t.Errorf("repo name %q", name)
	}
	assertHTTPComplete(t, none)
}

func TestVcsRepository_InheritsNoScanOfAnotherConfiguration(t *testing.T) {
	t.Parallel()

	previous := scannedGitHubRepository(t, php.ArrayOf("url", gitHubScanURL, "type", "github"))
	unscanned, err := NewVcsRepository(php.ArrayOf("url", gitHubScanURL, "type", "github"), newTestIO(), newConfig(t, t.TempDir()).ForHTTP(), httpmock.New(), nil, Options{})
	noErr(t, err)

	for name, config := range map[string]*php.Array{
		"other url":     php.ArrayOf("url", "https://github.com/composer/composer", "type", "github"),
		"other options": php.ArrayOf("url", gitHubScanURL, "type", "github", "only-branches", php.ListOf("main")),
	} {
		r, err := NewVcsRepository(config, newTestIO(), newConfig(t, t.TempDir()).ForHTTP(), httpmock.New(), nil, Options{})
		noErr(t, err)
		if r.InheritState(previous) {
			t.Errorf("%s: the repository inherits the scan", name)
		}
	}

	r, err := NewVcsRepository(php.ArrayOf("url", gitHubScanURL, "type", "github"), newTestIO(), newConfig(t, t.TempDir()).ForHTTP(), httpmock.New(), nil, Options{})
	noErr(t, err)
	if r.InheritState(unscanned) {
		t.Error("the repository inherits from one that never scanned")
	}
}
