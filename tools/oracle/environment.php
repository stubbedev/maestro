<?php
// The host the oracles describe, pinned as data so that any PHP records the
// same goldens. Composer reads these facts through functions and constants
// it names unqualified from its own namespaces, so the definitions below in
// those namespaces take the place of PHP's own:
//
//   Problem (resolver)   extension_loaded()
//   IniHelper (resolver) php_ini_loaded_file(), php_ini_scanned_files()
//   VersionSelector      PHP_MAJOR_VERSION, PHP_MINOR_VERSION,
//                        PHP_RELEASE_VERSION
//   Comparer             opendir(), readdir(): the entries in byte order
//   Factory              PHP_OS: Linux, whose cache directory follows XDG
//
// Factory::useXdg() reads is_dir('/etc/xdg') through a callable string,
// which no namespace intercepts; confine() hides /etc/xdg instead.
//
// A script requires this file, records, then calls assertRead() with the
// pinned functions its golden depends on, which fails the recording when
// Composer never called one of them: the golden would describe the PHP
// running it. Constants leave no trace when read; version.php checks the
// recommendation they decide instead.

namespace {
    final class OracleEnvironment
    {
        public const LOADED_EXTENSIONS = ['core', 'date', 'libxml', 'pcre', 'hash', 'json', 'spl', 'session', 'openssl', 'random', 'reflection', 'xml', 'bcmath', 'calendar', 'curl', 'ctype', 'dom', 'standard', 'fileinfo', 'filter', 'ftp', 'gd', 'gettext', 'gmp', 'iconv', 'intl', 'ldap', 'mbstring', 'mysqlnd', 'mysqli', 'zlib', 'pcntl', 'pdo', 'pdo_mysql', 'pdo_odbc', 'pdo_pgsql', 'pdo_sqlite', 'pgsql', 'posix', 'readline', 'exif', 'simplexml', 'sockets', 'soap', 'sodium', 'sysvsem', 'sqlite3', 'tokenizer', 'xmlreader', 'xmlwriter', 'zip', 'phar', 'zend opcache'];

        public const INI_FILES = ['', '@PHPINI-1@'];

        public const PHP_MAJOR_VERSION = 8;

        public const PHP_MINOR_VERSION = 4;

        public const PHP_RELEASE_VERSION = 26;

        public const PHP_VERSION = self::PHP_MAJOR_VERSION.'.'.self::PHP_MINOR_VERSION.'.'.self::PHP_RELEASE_VERSION;

        public const PHP_OS = 'Linux';

        public const EXTENSION_LOADED = 'extension_loaded';

        public const PHP_INI_LOADED_FILE = 'php_ini_loaded_file';

        public const PHP_INI_SCANNED_FILES = 'php_ini_scanned_files';

        public const READDIR = 'readdir';

        /** @var array<string, true> */
        private static array $read = [];

        public static function extensionLoaded(string $extension): bool
        {
            self::$read[self::EXTENSION_LOADED] = true;

            return in_array(strtolower($extension), self::LOADED_EXTENSIONS, true);
        }

        public static function iniLoadedFile(): string|false
        {
            self::$read[self::PHP_INI_LOADED_FILE] = true;

            return self::INI_FILES[0] === '' ? false : self::INI_FILES[0];
        }

        public static function iniScannedFiles(): string|false
        {
            self::$read[self::PHP_INI_SCANNED_FILES] = true;
            $scanned = array_slice(self::INI_FILES, 1);

            return $scanned === [] ? false : implode(",\n", $scanned);
        }

        public static function openDir(string $directory): \ArrayIterator|false
        {
            $entries = scandir($directory, SCANDIR_SORT_NONE);
            if ($entries === false) {
                return false;
            }
            sort($entries, SORT_STRING);

            return new \ArrayIterator($entries);
        }

        public static function readDir(\ArrayIterator $handle): string|false
        {
            self::$read[self::READDIR] = true;
            if (!$handle->valid()) {
                return false;
            }
            $entry = $handle->current();
            $handle->next();

            return $entry;
        }

        public static function confine(string ...$directories): void
        {
            if (ini_set('open_basedir', implode(PATH_SEPARATOR, $directories)) === false) {
                throw new \RuntimeException('confining file access to '.implode(', ', $directories).' failed');
            }
            if (@is_dir('/etc/xdg')) {
                throw new \LogicException('/etc/xdg is still visible after confining file access to '.implode(', ', $directories));
            }
        }

        public static function assertRead(string $script, string ...$readers): void
        {
            $unread = array_diff($readers, array_keys(self::$read));
            if ($unread !== []) {
                throw new \LogicException($script.': Composer never called the pinned '.implode(', ', $unread).'; the golden would describe the PHP running it');
            }
        }
    }
}

namespace Composer {
    const PHP_OS = \OracleEnvironment::PHP_OS;
}

namespace Composer\DependencyResolver {
    function extension_loaded(string $extension): bool
    {
        return \OracleEnvironment::extensionLoaded($extension);
    }
}

namespace Composer\XdebugHandler {
    function php_ini_loaded_file(): string|false
    {
        return \OracleEnvironment::iniLoadedFile();
    }

    function php_ini_scanned_files(): string|false
    {
        return \OracleEnvironment::iniScannedFiles();
    }
}

namespace Composer\Package\Version {
    const PHP_MAJOR_VERSION = \OracleEnvironment::PHP_MAJOR_VERSION;
    const PHP_MINOR_VERSION = \OracleEnvironment::PHP_MINOR_VERSION;
    const PHP_RELEASE_VERSION = \OracleEnvironment::PHP_RELEASE_VERSION;
}

namespace Composer\Package\Comparer {
    function opendir(string $directory): \ArrayIterator|false
    {
        return \OracleEnvironment::openDir($directory);
    }

    function readdir(\ArrayIterator $handle): string|false
    {
        return \OracleEnvironment::readDir($handle);
    }
}
