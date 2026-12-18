package eventdispatcher

import (
	"os"
	"strings"
	"testing"

	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/opcache"
	"github.com/stubbedev/maestro/internal/script"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/processmock"
)

var fakePHPExecCommand = strings.Join([]string{
	util.Escape("/usr/bin/php"),
	"-d", "allow_url_fopen=" + util.Escape("1"),
	"-d", "disable_functions=" + util.Escape(""),
	"-d", "memory_limit=" + util.Escape("1536M"),
}, " ")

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

func TestEventDispatcher_ScriptOpcacheGiven(t *testing.T) {
	root := t.TempDir()
	defines := opcache.ProjectDefines(root)
	if len(defines) == 0 {
		t.Fatal("no defines for a root")
	}
	expected := []string{fakePHPExecCommand}
	for _, define := range defines {
		expected = append(expected, "-d", util.Escape(define))
	}

	dispatchPhpScript(t, fakePHP{opcacheFileCacheSafe: true}, root, strings.Join(expected, " "))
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
