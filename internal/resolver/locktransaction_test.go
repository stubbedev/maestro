// Ports tests/Composer/Test/DependencyResolver/LockTransactionTest.php.

package resolver

import (
	"errors"
	"testing"

	"github.com/stubbedev/maestro/internal/config"
	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/repository/composerrepo"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/http/httpmock"
)

func TestLockTransaction_ValidateLocalPaths(t *testing.T) {
	dist := func(typ, url string) func(*pkg.Package) {
		return func(p *pkg.Package) {
			p.SetDistType(pkg.Str(typ))
			p.SetDistURL(pkg.Str(url))
		}
	}
	source := func(url string) func(*pkg.Package) {
		return func(p *pkg.Package) {
			p.SetSourceType(pkg.Str("git"))
			p.SetSourceURL(pkg.Str(url))
			p.SetSourceReference(pkg.Str("abc"))
		}
	}
	mirror := func(p *pkg.Package) {
		p.SetDistType(pkg.Str("zip"))
		p.SetDistURL(pkg.Str("https://example.org/foo.zip"))
		p.SetDistMirrors(php.ListOf(php.ArrayOf("url", "file:///srv/%package%.zip", "preferred", true)))
	}

	cases := []struct {
		name          string
		repositoryURL string
		configure     func(*pkg.Package)
		expectError   bool
	}{
		{"path dist from http repo", "https://example.org/packages.json", dist("path", "/srv/foo"), true},
		{"uppercase path dist from http repo", "https://example.org/packages.json", dist("PATH", "/srv/foo"), true},
		{"file dist from http repo", "http://example.org/packages.json", dist("zip", "FILE:///srv/foo.zip"), true},
		{"bare path dist from http repo", "https://example.org/packages.json", dist("zip", "/srv/foo.zip"), true},
		{"file source from http repo", "https://example.org/packages.json", source("file:///srv/foo.git"), true},
		{"relative source from http repo", "https://example.org/packages.json", source("../foo"), true},
		{"local mirror from http repo", "https://example.org/packages.json", mirror, true},
		{"remote urls from http repo", "https://example.org/packages.json", source("git@example.org:foo/bar.git"), false},
		{"path dist from local repo", "file:///srv/repo/packages.json", dist("path", "/srv/foo"), false},
		{"file dist from local repo", "file:///srv/repo/packages.json", dist("zip", "file:///srv/foo.zip"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.New(false, "")
			home := t.TempDir()
			if err := cfg.Merge(php.ArrayOf("config", php.ArrayOf("home", home, "cache-dir", home+"/cache")), "test"); err != nil {
				t.Fatal(err)
			}
			repo, err := composerrepo.New(php.ArrayOf("url", tc.repositoryURL), io.NewNullIO(), cfg, httpmock.New(), nil)
			if err != nil {
				t.Fatal(err)
			}

			p := pkg.NewPackage("foo/bar", "1.0.0.0", "1.0.0")
			tc.configure(p)
			p.SetRepository(repo)

			err = ValidateLocalPaths(p)
			if _, isSecurity := errors.AsType[*util.SecurityError](err); isSecurity != tc.expectError || (err != nil && !isSecurity) {
				t.Errorf("error %v, want a SecurityException: %v", err, tc.expectError)
			}
		})
	}
}
