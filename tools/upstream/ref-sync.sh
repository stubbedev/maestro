#!/usr/bin/env bash
# Recreates .ref/: the exact sources being ported, with their tests: the
# Composer release internal/upstream names and the libraries at the
# versions its composer.lock pins. A checkout at another tag is replaced.
#
# Needs git, php and composer, which only installs .ref/composer's
# dependencies. The dev shell's ref-sync (`just ref`) and CI's test job run
# it.
#
# Usage: tools/upstream/ref-sync.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
mkdir -p .ref

# clone REPO TAG DIR
clone() {
	local dir=.ref/${3:?}
	if [ -d "$dir" ] && [ "$(git -C "$dir" describe --tags --exact-match 2>/dev/null)" != "$2" ]; then
		rm -rf "$dir"
	fi
	[ -d "$dir" ] || git -c advice.detachedHead=false clone -q --depth 1 --branch "$2" "https://github.com/$1" "$dir"
}

# locked PACKAGE: its version in Composer's composer.lock
locked() {
	# shellcheck disable=SC2016
	php -r '
		foreach (json_decode(file_get_contents(".ref/composer/composer.lock"), true)["packages"] as $p) {
			if ($p["name"] === $argv[1]) { echo $p["version"]; exit(0); }
		}
		fwrite(STDERR, "ref-sync.sh: no $argv[1] in .ref/composer/composer.lock\n");
		exit(1);' "$1"
}

# library PACKAGE REPO DIR
library() {
	local version
	version=$(locked "$1")
	clone "$2" "$version" "$3"
}

release=$(tools/upstream/composer-version.sh)
clone composer/composer "$release" composer
library composer/semver composer/semver semver
library composer/class-map-generator composer/class-map-generator class-map-generator
library composer/spdx-licenses composer/spdx-licenses spdx-licenses
library composer/metadata-minifier composer/metadata-minifier metadata-minifier
library seld/jsonlint Seldaek/jsonlint jsonlint
library symfony/console symfony/console symfony-console
[ -f .ref/composer/vendor/autoload.php ] || (cd .ref/composer && composer install --no-dev --no-scripts -q)
