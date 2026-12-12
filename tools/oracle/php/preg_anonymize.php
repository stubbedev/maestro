<?php

/*
 * Machine-specific strings out of a PCRE capture (preg_collect.php): the
 * paths and names a capture logs on the developer's machine are replaced
 * with neutral placeholders of the same kind, so the committed corpus names
 * no one's machine. internal/testutil's TestTestdataNamesNoMachine checks
 * the result, internal/php's TestPregAnonymize this file.
 */

declare(strict_types=1);

/** The placeholders the machine's strings become. */
const ANON_WORKDIR = '/tmp/preg-capture-1000';
const ANON_ROOT = '/home/user/src/project';
const ANON_HOME = '/home/user';
const ANON_USER = 'user';

/**
 * The anonymizer for a capture made in $workdir (null: none) from the
 * repository at $root, with home directory $home, for anonymize(). Each
 * path is replaced as it is and in its preg_quote()d forms, as patterns
 * built from paths hold those (a quoted form equal to the path is the
 * path), and only where it is a whole path: followed by a directory
 * separator (quoted as the path is) or the end of the string, so a
 * sibling sharing its name as a prefix ("/dir/bar.phar" next to
 * "/dir/bar") keeps its name. The longest path is tried first, so the
 * repository inside the home directory becomes ANON_ROOT, not ANON_HOME
 * plus the rest.
 *
 * @return array{pattern: string, to: array<string, string>}
 */
function anonymizer(?string $workdir, string $root, string $home): array
{
    $paths = [$root => ANON_ROOT, $home => ANON_HOME];
    if ($workdir !== null) {
        $paths[$workdir] = ANON_WORKDIR;
    }

    $to = [];
    $separators = [];
    foreach ($paths as $from => $placeholder) {
        $from = (string) $from;
        if ($from === '' || $from === '/') {
            continue;
        }
        $to[$from] = $placeholder;
        $separators[$from] = '/';
        foreach ([null, '/', '#', '{'] as $delimiter) {
            $quoted = preg_quote($from, $delimiter);
            if (!isset($to[$quoted])) {
                $to[$quoted] = preg_quote($placeholder, $delimiter);
                $separators[$quoted] = preg_quote('/', $delimiter);
            }
        }
    }

    $keys = array_keys($to);
    usort($keys, static function (string $a, string $b): int {
        return strlen($b) <=> strlen($a) ?: strcmp($a, $b);
    });
    $alternatives = array_map(static function (string $key) use ($separators): string {
        return preg_quote($key, '{').'(?='.preg_quote($separators[$key], '{').'|\z)';
    }, $keys);

    return ['pattern' => '{'.implode('|', $alternatives).'}', 'to' => $to];
}

/**
 * $s with the machine's strings replaced: the paths of $anonymizer, a
 * string that is only the user name, and Nix store hashes (zeroed, keeping
 * the package's name).
 *
 * @param array{pattern: string, to: array<string, string>} $anonymizer
 */
function anonymize(string $s, array $anonymizer, string $user): string
{
    if ($user !== '' && $s === $user) {
        return ANON_USER;
    }
    if ($anonymizer['to'] !== []) {
        $s = preg_replace_callback($anonymizer['pattern'], static function (array $m) use ($anonymizer): string {
            return $anonymizer['to'][$m[0]];
        }, $s);
        if ($s === null) {
            throw new RuntimeException('anonymize: '.preg_last_error_msg());
        }
    }

    $s = preg_replace('{/nix/store/[0-9a-z]{32}-}', '/nix/store/'.str_repeat('0', 32).'-', $s);
    if ($s === null) {
        throw new RuntimeException('anonymize: '.preg_last_error_msg());
    }

    return $s;
}
