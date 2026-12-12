package plugin

import (
	"testing"

	"github.com/stubbedev/maestro/internal/config"
	"github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/repository/composerrepo"
	"github.com/stubbedev/maestro/internal/util/http/httpmock"
)

func TestShimAPI_LockTransactionValidateLocalPaths(t *testing.T) {
	requirePHP(t)
	withComposerRoot(t)

	rt, _, _ := newTestRuntime(t)
	start(t, rt)

	cfg := config.New(false, "")
	home := t.TempDir()
	if err := cfg.Merge(php.ArrayOf("config", php.ArrayOf("home", home, "cache-dir", home+"/cache")), "test"); err != nil {
		t.Fatal(err)
	}
	repo, err := composerrepo.New(php.ArrayOf("url", "https://example.org/packages.json"), io.NewNullIO(), cfg, httpmock.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	local := pkg.NewPackage("foo/local", "1.0.0.0", "1.0.0")
	local.SetDistType(pkg.Str("path"))
	local.SetDistURL(pkg.Str("/srv/foo"))
	local.SetRepository(repo)
	remote := pkg.NewPackage("foo/remote", "1.0.0.0", "1.0.0")
	remote.SetDistType(pkg.Str("zip"))
	remote.SetDistURL(pkg.Str("https://example.org/foo.zip"))
	remote.SetRepository(repo)

	got := evalPHP(t, rt, `
		$out = [];
		foreach (['local', 'remote'] as $k) {
			try {
				\Composer\DependencyResolver\LockTransaction::validateLocalPaths($vars[$k]);
				$out[] = $k.': accepted';
			} catch (\Composer\Exception\SecurityException $e) {
				$out[] = $k.': '.$e->getMessage();
			}
		}

		return implode("\n", $out);
	`, php.ArrayOf("local", rt.packageObject(local), "remote", rt.packageObject(remote)))

	want := "local: foo/local from " + repo.RepoName() + " has a path dist, which is only allowed in local repositories.\nremote: accepted"
	if got != want {
		t.Errorf("got %v\nwant %v", got, want)
	}
}
