package eventdispatcher

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/script"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/processmock"
)

const fakePHPExecCommand = "'/usr/bin/php' -d allow_url_fopen='1' -d disable_functions='' -d memory_limit='1536M'"

func dispatchPhpScript(t *testing.T, php fakePHP, opcacheRoot string, expected string) {
	t.Helper()
	process := processmock.New()
	d := newDispatcher(t, createComposerInstance(), bufferIO(t, console.VerbosityNormal), process)
	d.SetPHP(php)
	d.SetScriptOpcacheRoot(opcacheRoot)
	d.listenersFor = listenersReturning(scripts("@php foo.php")...)
	process.Expects([]processmock.Expectation{processmock.Shell(expected + " foo.php")}, true, nil)

	if _, err := d.DispatchScript(script.PostAutoloadDump, false, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestEventDispatcher_ScriptOpcacheKeptPerProject(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, "stale")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	longAgo := time.Now().Add(-2 * scriptOpcacheMaxAge)
	if err := os.Chtimes(stale, longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	d := newDispatcher(t, createComposerInstance(), bufferIO(t, console.VerbosityNormal), processmock.New())
	d.SetPHP(fakePHP{opcacheFileCacheSafe: true})
	d.SetScriptOpcacheRoot(root)
	dir, ok := d.scriptOpcacheDir()
	if !ok {
		t.Fatal("no opcache directory for a php that can keep one")
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || filepath.Join(root, entries[0].Name()) != dir {
		t.Fatalf("root holds %v, want only %s", entries, dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("mode %v, want 0700", info.Mode().Perm())
	}

	dispatchPhpScript(t, fakePHP{opcacheFileCacheSafe: true}, root, fakePHPExecCommand+" -d opcache.file_cache="+util.Escape(dir))
}

func TestEventDispatcher_ScriptOpcacheNotGiven(t *testing.T) {
	cases := map[string]struct {
		php  fakePHP
		root string
	}{
		"php that cannot keep one": {fakePHP{opcacheFileCacheSafe: false}, t.TempDir()},
		"no root":                  {fakePHP{opcacheFileCacheSafe: true}, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dispatchPhpScript(t, c.php, c.root, fakePHPExecCommand)

			if c.root == "" {
				return
			}
			entries, err := os.ReadDir(c.root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("root holds %v, want nothing", entries)
			}
		})
	}
}
