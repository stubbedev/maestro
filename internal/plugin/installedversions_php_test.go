package plugin

import (
	"os"
	"testing"

	"github.com/stubbedev/maestro/internal/php"
)

// Ports FilesystemRepositoryTest::testPrimeInstalledVersionsForVendorDir
// (tests/Composer/Test/Repository/FilesystemRepositoryTest.php) against
// the shim's FilesystemRepository.

func TestShim_PrimeInstalledVersionsForVendorDir(t *testing.T) {
	requirePHP(t)

	rt, _, _ := newTestRuntime(t)
	start(t, rt)

	for name, c := range map[string]struct {
		prefix          string
		expectedVersion string
	}{
		"valid file is used":             {"<?php ", "1.2.3"},
		"file with code is not included": {"<?php $GLOBALS['installed_php_included'] = true; ", ""},
	} {
		t.Run(name, func(t *testing.T) {
			vendorDir := t.TempDir() + "/vendor"
			if err := os.MkdirAll(vendorDir+"/composer", 0o777); err != nil {
				t.Fatal(err)
			}

			installed := c.prefix + "return array('root' => array('name' => 'acme/root', 'pretty_version' => '1.0.0', 'version' => '1.0.0.0', 'reference' => null, 'type' => 'library', 'install_path' => __DIR__ . '/../../', 'aliases' => array(), 'dev' => true,), 'versions' => array('acme/foo' => array('pretty_version' => '1.2.3', 'version' => '1.2.3.0', 'reference' => null, 'type' => 'library', 'install_path' => __DIR__ . '/../acme/foo', 'aliases' => array(), 'dev_requirement' => false,),),);\n"
			if err := os.WriteFile(vendorDir+"/composer/installed.php", []byte(installed), 0o666); err != nil {
				t.Fatal(err)
			}

			got := evalPHP(t, rt, `
				\Composer\Repository\FilesystemRepository::primeInstalledVersionsForVendorDir($vars['vendorDir']);
				$loader = new \Composer\Autoload\ClassLoader($vars['vendorDir']);
				$loader->register();
				try {
					$installed = \Composer\InstalledVersions::isInstalled('acme/foo');

					return [
						'installed' => $installed,
						'version' => $installed ? \Composer\InstalledVersions::getPrettyVersion('acme/foo') : '',
						'included' => array_key_exists('installed_php_included', $GLOBALS),
					];
				} finally {
					$loader->unregister();
				}
			`, php.ArrayOf("vendorDir", vendorDir))

			result, ok := got.(*php.Array)
			if !ok {
				t.Fatalf("result %#v", got)
			}

			installedFlag, _ := result.Get("installed")
			version, _ := result.GetString("version")
			included, _ := result.Get("included")

			if installedFlag != (c.expectedVersion != "") || version != c.expectedVersion {
				t.Errorf("isInstalled %v, version %q, want %q", installedFlag, version, c.expectedVersion)
			}

			if included != false {
				t.Error("installed.php was included")
			}
		})
	}
}
