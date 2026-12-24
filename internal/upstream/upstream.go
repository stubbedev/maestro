// Package upstream names the Composer release maestro ports, the one place
// it is named (docs/PORTING.md, "Following upstream"): Composer::VERSION
// and friends (internal/composer), the platform packages
// (internal/repository), the user agent (internal/util/http), the e2e phar
// (cmd/maestro) and tools/upstream/ref-sync.sh all read it from here.
//
// tools/upstream/bump.sh rewrites these constants from the release itself
// (its phar and sources), together with the shim's copies and the docs, so
// keep each on its own line in this form.
package upstream

const (
	// ComposerVersion is Composer::VERSION.
	ComposerVersion = "2.11.4"
	// ComposerReleaseDate is Composer::RELEASE_DATE, as the phar has it.
	ComposerReleaseDate = "2026-12-09 16:36:26"
	// ComposerPharSHA256 is the sha256 of the release's official
	// composer.phar (https://getcomposer.org/download/<version>/composer.phar),
	// which the e2e tests compare maestro with.
	ComposerPharSHA256 = "564e8ef1c09f08d3e3244b652e61379ee5153a8ea014debce0490ac9f81ec8de"
	// PluginAPIVersion is PluginInterface::PLUGIN_API_VERSION.
	PluginAPIVersion = "2.11.0"
	// RuntimeAPIVersion is Composer::RUNTIME_API_VERSION.
	RuntimeAPIVersion = "2.2.2"
)
