<?php
// The PHP the problem messages of solve.php describe, pinned as data so
// that any PHP records the same golden. Composer's Problem reads
// extension_loaded() and SolverProblemsException reads
// IniHelper::getAll(), which calls php_ini_loaded_file() and
// php_ini_scanned_files(); each is called unqualified from its namespace,
// so the functions below take the place of PHP's own. The golden records
// both lists, which the Go test's environment reports.

namespace {
    final class OracleEnvironment
    {
        public const LOADED_EXTENSIONS = ['core', 'date', 'libxml', 'pcre', 'hash', 'json', 'spl', 'session', 'openssl', 'random', 'reflection', 'xml', 'bcmath', 'calendar', 'curl', 'ctype', 'dom', 'standard', 'fileinfo', 'filter', 'ftp', 'gd', 'gettext', 'gmp', 'iconv', 'intl', 'ldap', 'mbstring', 'mysqlnd', 'mysqli', 'zlib', 'pcntl', 'pdo', 'pdo_mysql', 'pdo_odbc', 'pdo_pgsql', 'pdo_sqlite', 'pgsql', 'posix', 'readline', 'exif', 'simplexml', 'sockets', 'soap', 'sodium', 'sysvsem', 'sqlite3', 'tokenizer', 'xmlreader', 'xmlwriter', 'zip', 'phar', 'zend opcache'];

        public const INI_FILES = ['', '@PHPINI-1@'];

        private const READERS = ['extension_loaded', 'php_ini_loaded_file', 'php_ini_scanned_files'];

        /** @var array<string, true> */
        private static array $read = [];

        public static function extensionLoaded(string $extension): bool
        {
            self::$read['extension_loaded'] = true;

            return in_array(strtolower($extension), self::LOADED_EXTENSIONS, true);
        }

        public static function iniLoadedFile(): string|false
        {
            self::$read['php_ini_loaded_file'] = true;

            return self::INI_FILES[0] === '' ? false : self::INI_FILES[0];
        }

        public static function iniScannedFiles(): string|false
        {
            self::$read['php_ini_scanned_files'] = true;
            $scanned = array_slice(self::INI_FILES, 1);

            return $scanned === [] ? false : implode(",\n", $scanned);
        }

        public static function assertRead(): void
        {
            $unread = array_diff(self::READERS, array_keys(self::$read));
            if ($unread !== []) {
                throw new \LogicException('solve.php: Composer never called the pinned '.implode(', ', $unread).'; the golden would describe the PHP running it');
            }
        }
    }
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
