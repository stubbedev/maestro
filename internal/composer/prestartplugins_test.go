package composer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stubbedev/maestro/internal/eventdispatcher"
)

// prestartCounter is a script runtime counting its prestarts.
type prestartCounter struct {
	eventdispatcher.ScriptRuntime
	prestarts int
}

func (r *prestartCounter) Prestart() { r.prestarts++ }

// installedPHP is an installed.php listing one package of type typ.
func installedPHP(typ string) string {
	return `<?php return array(
    'root' => array(
        'name' => '__root__',
        'pretty_version' => 'dev-main',
        'version' => 'dev-main',
        'reference' => null,
        'type' => 'library',
        'install_path' => __DIR__ . '/../../',
        'aliases' => array(),
        'dev' => true,
    ),
    'versions' => array(
        'a/a' => array(
            'pretty_version' => '1.0.0',
            'version' => '1.0.0.0',
            'reference' => null,
            'type' => '` + typ + `',
            'install_path' => __DIR__ . '/../a/a',
            'aliases' => array(),
            'dev_requirement' => false,
        ),
    ),
);
`
}

// The Factory starts the script runtime ahead when the project's
// installed.php lists a plugin, and only then.
func TestFactory_PrestartsForInstalledPlugins(t *testing.T) {
	for _, tc := range []struct {
		name           string
		typ            string
		disablePlugins DisablePlugins
		disableScripts bool
		want           int
	}{
		{"plugin", "composer-plugin", PluginsEnabled, false, 1},
		{"legacy installer", "composer-installer", PluginsEnabled, false, 1},
		{"library", "library", PluginsEnabled, false, 0},
		{"plugins disabled", "composer-plugin", PluginsDisabled, false, 0},
		{"scripts disabled", "composer-plugin", PluginsEnabled, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MAESTRO_CACHE_DIR", t.TempDir())
			dir := factoryTempComposer(t, `{}`, `{}`)
			if err := os.MkdirAll(filepath.Join(dir, "vendor", "composer"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "vendor", "composer", "installed.php"), []byte(installedPHP(tc.typ)), 0o644); err != nil {
				t.Fatal(err)
			}
			rt := &prestartCounter{}
			f := &Factory{Runtime: testRuntime(t, 0), ScriptRuntime: rt}
			if _, err := f.CreateComposer(newBufferIO(t), nil, tc.disablePlugins, "", tc.disableScripts); err != nil {
				t.Fatal(err)
			}
			if rt.prestarts != tc.want {
				t.Errorf("%d prestarts, want %d", rt.prestarts, tc.want)
			}
		})
	}
}

// A script runtime that cannot start ahead is left alone.
func TestFactory_PrestartForPluginsNeedsAPrestarter(t *testing.T) {
	f := &Factory{ScriptRuntime: struct{ eventdispatcher.ScriptRuntime }{}}
	f.prestartForPlugins([]byte(installedPHP("composer-plugin")))
}
