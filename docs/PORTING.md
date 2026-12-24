# maestro and Composer

maestro is a Go port of Composer 2.11.4 and a drop-in replacement for it:
anything that drives Composer (people, CI, scripts, plugins, other tools)
works unchanged against maestro. It never runs or embeds composer.phar.
`php` is only used where Composer itself executes PHP code on the project's
behalf: scripts, plugins (through maestro's own PHP shim), platform
detection and `exec`.

Compatibility is defined by a contract, not by byte-for-byte output
everywhere: what tools and people depend on is frozen and matches Composer
exactly; how errors and diagnostics are presented is maestro's own. "The
contract" below says which is which.

This document is the reference for changing maestro as Composer moves: the
contract, how upstream releases are followed, the deliberate deviations,
the layout, and the conventions and tests every change keeps.

## The contract

### Frozen: identical to Composer, byte for byte

- **CLI surface.** Commands and their aliases, arguments, options, short
  options, defaults, validation (what is accepted and what is refused),
  `help` contents, `list`'s commands, their order and descriptions, every
  `list --format` and `list --raw` output, and option
  suggestions/completion. The banner heading `list`'s text output is
  maestro's (deviation 8).
- **Exit codes**, for every outcome, including partial ones
  (`outdated --strict`, `audit` with advisories or abandoned packages,
  `validate` with warnings, `check-platform-reqs` failures, script failures
  passing their code through).
- **Files written.** composer.json and composer.lock (key order,
  indentation, escaping, trailing newline, content-hash), everything in
  vendor/composer/* (autoloaders, installed.json, installed.php,
  platform_check.php), vendor/bin proxies, the installed package trees
  (deviation 1 states the exact guarantee), `archive` output, and the
  caches Composer shares with maestro (repository metadata, dist archives,
  VCS mirrors) in Composer's layout.
- **Inputs read.** composer.json schema and semantics, config keys,
  auth.json, `COMPOSER*` environment variables, repository protocols and
  their metadata formats, version and constraint semantics, resolution
  results (same lock for the same inputs and repositories).
- **Machine-readable output.** Every `--format=json`, `--format=summary`
  and other non-table format (`show`, `outdated`, `audit`, `licenses`,
  `fund`, `search`, `check-platform-reqs`), `show --name-only`/`-N`,
  `show --path`/`-P`, `config <key>` reads and `config --list`,
  `status`, `depends`/`why` and `prohibits`/`why-not`, `--version`'s first
  line, and anything else tools or CI are known to parse. Which stream a
  line goes to (stdout or stderr) is frozen for all output, since scripts
  redirect them separately. Undecorated output (`--no-ansi`, no tty)
  carries no escape sequences.
- **Interaction.** Which questions are asked, in which order, their
  defaults, and what `--no-interaction` answers.
- **Scripts and events.** Which run, in which order, with which arguments,
  working directory, environment (`COMPOSER_*`, `PATH` with vendor/bin,
  `COMPOSER_DEV_MODE`, ...) and stdio, and how their exit codes propagate.
- **Plugin API.** What docs/PLUGINS.md specifies: plugins see Composer's
  classes, methods, events and exception classes, and keep working.

### Free: maestro's own

- **Error rendering.** No need to imitate PHP's exception boxes, PHP class
  names, "In File.php line N:" headings, "Exception trace:" call stacks at
  `-v`, TypeError sites or `phar://` source paths. The information (what
  failed, on which input, what to do) and the exit code stay.
- **Warnings and deprecation notices.** Same information, maestro's
  wording and format.
- **Transport errors.** Clear messages instead of curl's or PHP's stream
  wrapper's exact strings.
- **`-v`/`-vv`/`-vvv` debug output.** For debugging maestro, not a mirror
  of Composer's internals.
- **Human progress output of successful runs** ("Loading composer
  repositories with package information", "Installing x/y (1.0.0)", the
  update summary, ...). Users and documentation expect it, so it keeps
  Composer's text unless there is a reason to change it, but it is not
  frozen.

maestro's own format for errors, warnings, deprecation notices and hints
is `internal/ui`'s: a labelled headline with the message,
then its causes (previous errors), what the input may have meant ("Did
you mean this?"), hints, the usage of a command given wrong input
(wrapped to the terminal when decorated) and, at `-v`, debugging details
(Go error types, a plugin exception's PHP trace, the exit code). The
alternatives come from the error (`console.Alternativer`): a command's
or namespace's (Symfony's), a mistyped long option's and a package's
that `require` could not find (Composer's), and the installed packages a
name given to `show` may have meant (maestro's, by the same Levenshtein
rule, `console.FindAlternatives`). The error's message keeps Composer's
"Did you mean" block for plugins; `ui.DidYouMean` is the one definition
of that block, so the rendering takes exactly it out of the message.
Other free output keeps Composer's
text without having to match it exactly, and nothing is built only to
reproduce PHP's presentation.

### Presentation of free output

maestro's own presentation (error rendering, warnings, progress, prompts)
is `internal/ui`'s, styled and laid out with lipgloss, under these rules:

- Only on the free surface. Machine-readable output, files and anything
  else frozen are written as Composer writes them, never through a
  renderer.
- Styling only when decorated: with `--no-ansi`, `NO_COLOR`, a non-tty
  stream or Composer's own decoration rules saying no, output is plain
  text with no escape sequences, as Composer's is. Verbosity flags
  (`-q`, `-v`...) keep their meaning.
- Interactive components only where Composer asks a question on a tty and
  interaction is on; the question asked, its default and the
  `--no-interaction` answer stay frozen, and a non-tty or
  `--no-interaction` run never starts a TUI.
- Streams stay frozen: what Composer writes to stderr, maestro writes to
  stderr, whatever renders it.
- Windows consoles and `"\r\n"` endings (see "Line endings") keep working.
- Rendering lives in one place (a maestro-owned package over
  `internal/console`/`internal/io`), not scattered through the ports, so
  ported code keeps reporting information and the renderer decides how it
  looks.
- One theme. `internal/ui`'s palette is a set of typed roles
  (`ui.Role`: success, notice, warning, danger, highlight, accent, muted,
  emphasis, package, version, link, ...) on the 16 ANSI colours, with
  backgrounds only where Composer has them (`<question>`, `<error>`,
  `<warning>`, init's banner).
  Everything styled takes its look from a role: diagnostics
  (`Diagnostic.Lines`), Composer's formatter tags through one table
  (`ui.ComposerTags`: `info`, `comment`, `question`, `error`, `warning`,
  `highlight`, registered by `Factory::createAdditionalStyles`), and
  maestro's own text through each role's tag (`ui.RoleX.Wrap(text)`,
  `<maestro-x>`, which every formatter knows) or its inline style
  (`Inline()`, to combine with `href=`). Frozen output carries Composer's
  tags, so each tag's role is the tag's style in Composer, byte for byte
  with `--ansi` (`<error>` white on red, `<warning>` black on yellow,
  `<info>` green, ...; a test compares them with Symfony's styles), and
  every role's escape sequences are built as Symfony builds a style's: a
  set and an unset code per attribute (`\e[32m...\e[39m`), never a full
  reset, so text after a role keeps the styles around it. Diagnostics
  use the danger and warning roles; links stay OSC 8 hyperlinks. No package but
  `internal/ui` and the formatter engine in `internal/console` writes a
  colour or escape sequence of its own, which a test enforces.
- Progress and prompts on a terminal. When the error output is
  decorated and a terminal (`console.IsStyledTerminal`), the progress
  bar is drawn as a solid line in the theme (`ui.ProgressBar`), and a
  question read from an interactive terminal is marked with an accent
  `?` before its text (`ui.Prompt`). Both stay line-based, in
  `internal/console`'s progress bar and question helper: Composer's
  questions (autocompletion, hidden answers, attempts) and its one-line
  redraw already work on every console, so no full-screen program takes
  over the terminal. Glyphs (`ui.Glyph`) fall back to ASCII on a Windows
  console without the UTF-8 code page or a non-UTF-8 locale. The texts,
  defaults, answers and streams are Composer's.
- Reports for people, colour only. Every `--format` value a command
  offers is classified once, with its surface (`ui.Formats` of
  `ui.Format{Name, Surface}`; `ui.Frozen` or `ui.Free`), and the option's
  suggestions are built from that table, so no format exists
  unclassified; a test checks every such option against the contract
  (`text` and `table` free, `json`, `plain`, `summary` and any other
  frozen). Free text output is styled through `Surface.Style(role,
  text)`, which leaves frozen output alone: the same characters in the
  same columns as undecorated, with colour added (licences by OSI
  approval, fund's vendors and links, check-platform-reqs' providers,
  suggests' packages and reasons, show's descriptions and tree
  constraints). `suggests --list` stays Composer's, as do `depends`,
  `prohibits` and every frozen format. A test strips the escape
  sequences of each command's decorated text output and compares it
  with the undecorated output. The one free format whose shape changes is
  audit's `table`: decorated, its advisories are a report
  (`ui.AdvisoryReport`) grouped by package, the most severe first, with
  a severity badge, the title wrapped to the terminal and every other
  field (IDs and URL as links, an ignored advisory's reason) beneath it;
  undecorated it is Composer's tables, byte for byte.
- Dependency resolution failures. `internal/resolver` builds a typed
  model of a SolverProblemsException (`ProblemReport`: per problem, its
  statements as `ui.Statement`s, each with the package stating it and its
  versions, the requirement or conflict, why it is or is not satisfiable,
  and Composer's line; then the hints) and renders it twice. Composer's
  text is the undecorated output, the GitHub Actions annotation and what
  `getPrettyString` returns; on a decorated error output the problems are
  a report (`ui.ProblemReport`): each statement's packages and
  constraints in their roles, why a requirement fails beneath it with
  `✖`, a requirement nested under the one that pulled its package in, and
  the hints as `Hint:` items. As with audit's table, its shape changes, so
  the check that decorated output without escape sequences is the
  undecorated output does not apply to it.
- diagnose. Its report is free (only its exit code and checks are
  frozen). Undecorated it is Composer's lines plus `Maestro version: X`
  after `Composer version`, so a report says which tool ran; decorated
  it is a check list (`ui.CheckList`): the facts (versions, binaries) in
  a label column, then one line per check with its outcome's glyph
  (`✔`, `!`, `✖`; `OK`, `WARN`, `FAIL` without Unicode) and what a
  passed check found, a warning's or failure's messages beneath it as a
  diagnostic. Each check's line is written once it has a result.
- The install/update summary. Each operation line's bullet is a
  mark (`ui.Mark`, through `operation.Item`/`InstallItem`/...): "-"
  undecorated, decorated a glyph in a role (`+` install, `↑` upgrade,
  `↓` downgrade, `−` removal). "Lock file operations"/"Package
  operations" are a tally (`ui.Tally`) whose zero counts are muted; the
  "Nothing to ..." lines, "Generating autoload files", the funding and
  suggestion pointers are muted. The text, lines, streams and verbosity
  are Composer's. maestro's tags (`<maestro-...>`) never reach a PHP IO
  or output a plugin hands maestro: `ui.Foreign` turns them into
  Composer's inline styles first.

## Reference sources

`.ref/` (gitignored) holds the exact Composer sources maestro follows, with
their tests; `ref-sync` (in the dev shell, also `just ref`; it runs
`tools/upstream/ref-sync.sh`, as CI's test job does) recreates it at the
pinned release:

| Path | What |
| --- | --- |
| `.ref/composer` | composer/composer at tag 2.11.4 (`internal/upstream`), with `vendor/` installed (`--no-dev`) |
| `.ref/semver` | composer/semver |
| `.ref/class-map-generator` | composer/class-map-generator |
| `.ref/spdx-licenses` | composer/spdx-licenses |
| `.ref/metadata-minifier` | composer/metadata-minifier |
| `.ref/jsonlint` | seld/jsonlint |
| `.ref/symfony-console` | symfony/console (its tests; `tools/oracle/console/table.php` reads `Tests/Helper/TableTest.php`) |

The tests that read `.ref/composer` get it from `upstreamtest.Checkout`
(`internal/upstream/upstreamtest`): without it they skip, or fail with
`MAESTRO_REQUIRE_REF=1`, which CI's test job sets.

The libraries are checked out at the versions Composer's composer.lock
pins, and so are the others Composer ships, ported from
`.ref/composer/vendor/`: symfony/console (the subset in
`internal/console`), justinrainbow/json-schema (the parts in
`internal/json/jsonschema`) and composer/ca-bundle (`internal/util/http`).

The PHP source is the specification of behaviour. For the frozen surface,
when the Go and PHP disagree, the Go is wrong: a change follows the PHP
faithfully, including its quirks, ordering, messages and edge cases, and
does not "improve" it unless it is one of the deliberate deviations below.
For the free surface, the PHP decides what information is reported and
when, not its exact presentation.

## Following upstream

maestro tracks the latest stable Composer. Its release is named in one
place, `internal/upstream`: the version, the release date, the plugin and
runtime API versions and the official phar's sha256. The Go code
(Composer::VERSION, the platform packages, the user agent, the banner),
the e2e tests and `ref-sync` (which checks out the libraries at the
versions that release's composer.lock pins) read it from there; scripts
through `tools/upstream/composer-version.sh`. Tests check the shim's
copies of the constants against it.

`tools/upstream/bump.sh <version>` (`just bump-composer <version>`) moves
the pin: it downloads the release's phar, checks its sha256 against
getcomposer.org's, reads the constants out of it and rewrites
`internal/upstream`, the shim's constants and the docs that name the
release.

`.github/workflows/upstream-composer.yml` checks Composer's releases
daily. It opens an `upstream` issue for each newer one (pre-releases
included, titled as such) with its release notes, the compare link, a
diffstat of every changed file under `src/` and `tests/`,
`res/*.json` and composer.lock, grouped by area, the bundled libraries its
composer.lock changes and what is left to port, and for the newest
stable one opens the bump PR (`tools/upstream/bump-pr.sh`), linked from
the issue.

Taking a release in:

1. Merge nothing until the release's changes are in: the bump PR's branch
   moves the pin, and the changes follow on the same branch.
2. Run `just ref` so `.ref/` holds the new release, and go through the
   issue's diffstat: each change to a ported PHP file lands in the Go file
   that names it in its header (`// Ports src/Composer/...`), each changed
   PHPUnit test or fixture in its Go port and `testdata/`.
3. Regenerate what is generated from Composer's sources when they changed:
   the oracles' goldens (`tools/oracle/<package>`), the shim's vendored
   libraries (`tools/shimvendor`) and its API stubs, parity golden and
   method body record (`tools/shimgen`); bring every method body it marks
   `unreviewed` in `internal/plugin/testdata/apibodies.txt` in line with the
   release, then replace `unreviewed` with the release's version
   (docs/PLUGINS.md §9.2). Then run `just shim-lines` (`tools/shimlines`),
   which fails on every `@line` annotation of the shim whose line in
   Composer's source no longer makes the annotated call, naming the line
   where that call now is; correct those numbers.
   Copy the CA bundle Composer ships,
   `.ref/composer/vendor/composer/ca-bundle/res/cacert.pem`, over
   `internal/util/http/res/cacert.pem`; `TestCaBundle_FollowsComposer`
   fails while the two differ.
4. `just check`, then `just e2e`, which compares maestro with the new
   release's phar.

## Deliberate deviations

These change frozen behaviour on purpose; nothing else may.

1. **Package store, pnpm style.** Dist archives are extracted once into a
   per-file content-addressed store (`internal/store`) shared by every project
   and git worktree on the machine. Files are imported into `vendor/` as
   pnpm's `auto` does: reflink clone where the filesystem can, else
   hardlink, else copy (`MAESTRO_PACKAGE_IMPORT_METHOD=clone|hardlink|copy`
   forces one method). On Linux, `auto` hard-links the files of a release
   into the project whose install extracted it, which writes each file
   once. Composer plugins (`composer-plugin`,
   `composer-installer`) are never hard-linked, since plugins rewrite their
   own files in place. Accepted risk, as with pnpm: a tool that writes in
   place into a hard-linked vendor file changes that file in every project
   linked to it until their next install of the release; the store notices
   before importing it again (size, mode and a hash-derived modification
   time are checked on every import) and heals itself, so the edit never
   reaches a later install. The dist archives stay in Composer's files
   cache exactly as Composer keeps them, which decides "Loading from cache"
   vs "Downloading" and heals the store. File contents, modes, symlinks and
   directory layout match what Composer + `unzip` would produce; file
   mtimes are not preserved. internal/store's documentation states the
   exact guarantees. Source installs cloned from the mirror cache are kept
   in the store too, `.git` included, and imported unshared instead of
   cloned again when the mirror, the reference, git and its configuration
   are unchanged; their reflog times, index stat data and untracked-cache
   ident (the work tree path) are rewritten to what a fresh clone would hold (`internal/downloader/vcs/gitstore.go`).
   The store lives in maestro's own cache directory ("maestro's own
   caches"). Releases not used for `cache-files-ttl` are pruned, at most
   once a day, by a command that installed packages, once it is done.
2. **No external extractors.** zip/tar/gz/bz2/xz extraction is native Go
   (`internal/archive`), reproducing exactly what Composer's preferred path
   (system `unzip -qq`, `tar`) produces on Unix. In macOS's C locale, unzip
   writes U+0080 to U+00FF as Latin-1 bytes APFS refuses and Composer falls
   back to ZipArchive; maestro refuses such names there rather than
   escaping them as glibc's unzip does. On Windows, where Composer extracts
   zips with ZipArchive or 7-Zip, maestro extracts as unzip would on Unix.
3. **Speed.** Parallelism and caching wherever results stay identical
   (see "maestro's own caches" for what is kept between runs).
   Repository packages read back from the decoded metadata cache are
   skeletons: the properties the solver reads (name, versions, type,
   links, default branch flag, abandoned value, branch alias) and the
   extra, which plugins read of whole pools (symfony/flex), are set at
   once, all others the first time any method reads or sets one
   (`internal/pkg/lazy.go`), so the tens of thousands of versions a pool
   holds and drops are never loaded in full. A version is loaded as a
   skeleton only when loading the rest later gives exactly what loading
   it at once gives (`loader.SkeletonChecker`: the full load succeeds, has no
   side effect, and its release date does not depend on the current
   time).
   The `rm -rf <dir>` Composer's Filesystem runs to remove a directory
   (a package being uninstalled, a temporary directory) is done
   in-process, with rm's exit status and still logged at `-vvv` as the
   command it stands for (`internal/util/process_builtin_unix.go`).
   One request goes elsewhere: a zip dist at Packagist's
   `https://api.github.com/repos/{owner}/{repo}/zipball/{ref}`, which
   GitHub only redirects to
   `https://codeload.github.com/{owner}/{repo}/legacy.zip/{ref}`, is
   requested there (the same bytes; the files cache keys on the original
   URL), from the original URL when that fails in any way, and never when
   a `PRE_FILE_DOWNLOAD` listener could change the request
   (`internal/downloader/codeload.go`).
   Requests known to come next are prefetched: Composer repositories'
   metadata, and the GitHub driver's reads of a repository (its
   composer.json, root commit, tags, branches and funding file) as soon
   as its root identifier is known
   (`internal/repository/vcs/githubprefetch.go`).
   A prefetch carries the origin's stored credentials as the request
   itself would, without announcing them; only `custom-headers`
   credentials are never prefetched. The request that follows takes the
   prefetched response, and announces the credentials as Composer does.
   When a command builds Composer again in the same run (`require`,
   `remove` and `raise` do after writing composer.json), the repositories
   of the new instance inherit what those of the same configuration
   learnt in the previous one (`repository.StateInheritor`): a Composer
   repository the metadata URLs it found fresh, read from the cache
   without a request, and those it found missing; a VCS repository read
   with the default drivers and loader its scan, whose package data it
   loads again instead of reading the repository again.
4. **self-update** updates maestro from its GitHub releases.
5. **Plugins** run in maestro's own PHP shim (`internal/plugin/php`), which
   reimplements Composer's public PHP plugin API, not Composer's code.
6. **`--version`** prints Composer's exact lines, then one extra stderr
   line, `Maestro version X`, so people can tell which tool they run;
   anything parsing stdout or the first line sees Composer's output.
7. **No stray empty `vendor/bin`.** Composer's
   `BinaryInstaller::removeBinaries` creates the bin dir even when the
   removed package has no binaries, so an emptied bin dir survives or not
   depending on the order removals finish. maestro only touches the bin dir
   for packages with binaries: an empty bin dir is never created by a
   removal, and the last binary removed takes it away.
8. **The `list` banner** (also a bare `maestro`), like deviation 6, says
   which tool runs: maestro's logo and `Maestro version X (Composer
   2.11.4 compatible)` replace Composer's logo and long version, decorated
   or not, piped or not. Only the banner changes: the usage, options and
   commands below it, `list --raw` and `list --format=json|xml|md` stay
   Composer's (`TestHelp_List` and the e2e tests compare all of it but the
   banner).
9. **OSV advisories, opt-in.** With `MAESTRO_OSV_ADVISORIES=1` in the
   environment (off by default; not a composer.json `config` key, which
   `composer config` would refuse), the advisories osv.dev has for the
   `Packagist` ecosystem are added to those the repositories provide,
   wherever Composer looks advisories up: `audit` (its output in every
   format and its exit code), the audit after `install`/`update`, and
   with `policy.advisories.block` on, which versions resolve
   (`internal/advisory/osv.go`). Packagist's feed already holds the GitHub
   Advisory Database and FriendsOfPHP's advisories; OSV adds others, such
   as the Drupal security team's `DRUPAL-CORE-*` advisories of
   `drupal/core`. maestro asks `https://api.osv.dev/v1/querybatch` which
   vulnerabilities each package has, then `/v1/query` for the records of a
   package whose vulnerabilities it has not kept with the same
   modification times ("maestro's own caches", `osv`); every request has
   Composer's 10 second POST timeout, and a failure is an unreachable
   repository under `policy.ignore-unreachable`. A record's
   `introduced`/`fixed`/`last_affected`/`limit` events (`ECOSYSTEM` and
   `SEMVER` ranges) become a Composer constraint (`>=introduced <fixed`,
   `<=last_affected`; its listed versions when no range can be read), its
   ID the advisory ID, its summary the title, its first CVE alias the CVE,
   its osv.dev page the link and GitHub's severity (`moderate` as
   `medium`) the severity, with `OSV` as the source. An OSV record whose
   ID or an alias (GHSA, CVE) is a repository advisory's ID, CVE or
   source ID is left out. With it on, the repositories are always asked
   for complete advisories, so that duplicates can be told apart, and an
   update keeps no resolution (`resolution`), since OSV's answer cannot be
   revalidated.

10. **`raise`, maestro's own command** (`internal/command/raise.go`),
    moves composer.json's requirements to their latest releases, new major
    versions included, then resolves and installs them in one update, as
    `ncu -u` does for npm. Composer has no equivalent: `update` with
    `bump` only raises lower bounds within the existing ranges.
    `upgrade`, the obvious name, is already `update`'s alias, so the
    command is `raise`. It is listed among Composer's commands, so `list`
    (every format, styled or not), `help` and the completion of command
    names describe it too; everything else they show is Composer's
    (TestHelp_List and TestHelp_ListJSON compare it with Composer's
    output, raise left out, as the end-to-end tests do in every format
    and in `_complete`, and `help raise` has its own golden). It adds no
    composer.json `config` key, and every other command behaves exactly
    as before.
    - Each requirement of `require` and `require-dev` (`-D`/`-R`, package
      names or patterns as `bump` takes them) is raised from its locked
      version (the installed one without a lock file; a lock file must be
      up to date) to the version `show --latest` would report
      (`internal/command/latest.go`: `minimum-stability`, `prefer-stable`,
      `@stability` flags, the platform and `--ignore-platform-req(s)`,
      the blocking cooldown policy), skipping the versions the update
      policy would not load (security advisories and filter lists, as
      `update` blocks them), so a raise never targets a version the
      update then refuses. `--target=minor` and `--target=patch`
      look as `show --latest --minor-only` and `--patch-only` do.
      Platform requirements are never touched.
    - A constraint keeps its operator: a caret constraint becomes the one
      `require` recommends for the release
      (`VersionSelector::findRecommendedRequireVersion`, `^1.2` to `^3.1`)
      with at least as many version parts as it had (`^2.5.108` to
      `^2.5.139`),
      a tilde constraint keeps its number of version parts (`~1.2` to
      `~3.1`, `~1.2.3` to `~3.1.4`) and an exact version becomes the
      release's (`1.2.3` to `3.1.4`); a stability flag is kept. Any other
      constraint (`||`, ranges, wildcards, `*`, branches, aliases) is
      reported and left as it is, as is a requirement nothing locks or
      installs. A requirement whose lower bound the new constraint would
      not raise (`^0.21` at 0.21.0, `^4` at 4.0.0) is not raised.
    - The raises are resolved first, without changing anything, as
      `require --with-all-dependencies` would update them; every trial
      resolution overrides the root requirements in memory on the one
      Composer instance, so the repositories load once. When they do not
      resolve together, the raises the solver's problems involve (the
      root requirements, locked packages and required packages its rules
      name) are set aside until the rest resolves; then each raise set
      aside is tried again, in order, on top of what resolves. While it
      does not resolve, the other raises set aside that the problems
      involve join it, so that raises which only resolve together (a
      library's new major and the packages that need it) are raised
      together. A requirement whose raise still does not resolve is held
      back: raised instead to the latest release that resolves on top of
      the others, its newer releases taken one per constraint they
      rewrite to and searched in halves (a release that resolves is
      taken to have older ones that do too; the one found always
      resolved), or kept as it is when none of them resolves. Both are
      reported with the solver's explanation of why the latest release
      does not resolve. When the problems involve no raise, the
      requirements do not resolve as they are, and raise fails with the
      problems. Otherwise composer.json is rewritten through the JSON
      manipulator (keeping its formatting, as `bump` does) and the
      update runs; if it fails or is interrupted, composer.json and
      composer.lock are restored (a lock file that did not exist is
      removed).
    - Its progress goes to stderr: each phase (looking up the latest
      releases, resolving, retrying the raises set aside, looking for
      the latest releases that resolve of those that do not) is, on a
      styled terminal outside CI, a live line redrawn every 100ms: a
      spinner, the phase's title, a bar of the steps done when they are
      counted, the time elapsed and the step in hand, so a wait nothing
      can shorten still shows it is going. What maestro writes meanwhile
      is written above the line (`console.LiveLine`). The line is
      replaced by the phase's outcome; elsewhere each phase is a line with
      its title and one per step worth logging. The install itself is
      `update`'s, with its output.
    - `--dry-run` only reports. The report is a table (package, section,
      old and new constraint, the level the lower bound jumps: `patch`,
      `minor` or `major`, coloured as `ncu` does: green, cyan, red) and a
      tally of the raises per level on stdout, with the skipped, held
      back and kept requirements on stderr, or with `--format=json` one
      object on stdout: `raises` (`name`, `section`, `from`, `to`,
      `version`, `level`), `skipped` (`name`, `section`, `constraint`,
      `reason`: `not-installed`, `unsupported-constraint`, `no-release`
      or `behind-constraint`), and `held-back` and `kept` (the keys of the
      raise to the latest release, which does not resolve, and
      `problems`; a held back requirement's raise is in `raises`). A dry
      run does not resolve, so its `held-back` and `kept` are always
      empty.

11. **zsh completion.** Composer's Symfony Console (5.4) completes bash
    only, and zsh's own `_composer` function knows a fixed list of
    Composer's commands, so maestro's own (`raise`) and plugin and script
    commands complete in neither. `completion zsh` dumps Symfony Console
    6.2's zsh script (`internal/console/resources/completion.zsh`, which
    passes the script version with `-S` as the bash script does), and
    `_complete --shell=zsh` answers it as Symfony's
    `ZshCompletionOutput` does: one suggestion per line, an option
    followed by a tab and its description. Every command, option and
    value bash completes, zsh completes. Unlike Symfony's script, maestro's
    also works installed as `_composer` on `$fpath` (it completes on its
    first, autoloaded call instead of only registering itself), and when
    the `composer` on `PATH` is Composer itself, whose `_complete` refuses
    zsh, it asks for the bash answers instead, so Composer's commands and
    options still complete there, without descriptions. The completion commands name the
    supported shells (`_complete`'s `--shell` description, `completion`'s
    help and its unsupported-shell errors), so there they say "bash",
    "zsh" where Composer says "bash"; the tests and the end-to-end suite
    write maestro's shells as Composer's
    (`console.WithComposerCompletionShells`) and compare the rest.
    `completion bash` is Composer's script, byte for byte.

12. **Compiled PHP kept between runs.** The php processes maestro starts
    keep what they compile in an opcache file cache instead of compiling
    the framework again each time: the command line of `@php`,
    `@composer` and `composer` scripts (`getPhpExecCommand`, which plugins
    can read too) ends with `-d opcache.file_cache=<dir> -d
    opcache.file_cache_only=1`, and the plugin runtime's php starts with
    the same two settings. A Laravel application's `package:discover` and
    `vendor:publish` after an unchanged install go from ~0.7 s to ~0.2 s
    each, and `ComposerScripts::postAutoloadDump`, which requires the
    autoloader in the plugin runtime, from ~0.14 s to ~0.03 s. `<dir>` is
    a directory per project (by working directory) in maestro's own
    caches (`opcache`, `internal/opcache`). Only when that php, as the
    probe loads it, is the one started and can be given these settings
    without changing what any script runs
    (`platform.Snapshot.OpcacheFileCacheSafe`): opcache is on for the CLI,
    has no `opcache.file_cache` of its own and preloads nothing (preloading
    needs the shared memory `file_cache_only` gives up), and
    `opcache.validate_timestamps`, `opcache.file_cache_consistency_checks`
    and `opcache.file_update_protection` are on, so a cached script is
    compiled again once its file changes, a file changed in the last
    seconds is never cached and one being written by another php is never
    read back. The plugin runtime never gets them when it is started as
    the Xdebug restart starts it, which turns opcache off. Otherwise the
    command lines are Composer's.

### maestro's own caches

Besides Composer's caches, which it keeps exactly as Composer does,
maestro keeps caches of its own in its cache directory (`MAESTRO_CACHE_DIR`,
else `$XDG_CACHE_HOME/maestro`, else the platform cache directory;
`internal/cache.Dir`). `internal/cache` (`own.go`) names every one of them,
and a test fails when this table and it disagree.

Under `--no-cache`, or when that directory cannot be created or written
(a build sandbox with no home), they live in a directory created for the
run and removed when it ends, so a command needs no writable home and
leaves no cache behind, as Composer's does. Without `--no-cache` the run
warns, in the words of Composer's `Cannot create cache directory` warning.

Every entry is used only when it provably matches what it was made from:
the same bytes (decoded JSON), the same content hash (parse results), or
the same identity of every file it depends on (device, inode, mode, size,
modification and change times; an identity too close to the time the
entry was written is not trusted, as git treats racily clean index
entries). Anything else is computed again and the entry overwritten, so
a stale entry costs time and never changes frozen output.

Every entry also carries the version of its format (`fsstate.Format`,
named in the table), which covers how an entry is written and read and
the code computing what it holds: the class map parser and scans, the
JSON decoder and php's binary form, the p2 codec and the speculation
whose loads the p2 indexes record, the schema validation and Composer's
schemas, the archive extraction rules. An entry is used by any maestro of
the same version, whichever build wrote it, so upgrading maestro keeps
the caches unless that code changed; nothing is keyed on maestro's own
binary. `internal/cache`'s `TestOwnFormats` keeps the versions honest:
it fingerprints the declarations each version covers (from its roots,
every function, method, type, constant and variable of the module they
refer to, transitively, the methods interface calls and the standard
library can reach, the init functions of the packages whose variables
they read, as tokens without comments, with the files they embed) and
fails when a fingerprint is not the one recorded for the current version
in `internal/cache/testdata/formats.txt`, so a change to that code cannot
land without a new version. What an entry is keyed on as it is used (the
probe script, a release's archive rules) is left out of the fingerprint.
Only `cacert`, named by the hash of what it holds, and `opcache`, which
php writes and validates itself, have no version.

`clear-cache` clears each together with a Composer cache directory,
silently (its output stays Composer's): what follows `cache-dir` goes
with a full clear of it, so a full `clear-cache` leaves none of maestro's
derived data behind; `--gc` ages only the store and the decoded metadata,
as each other cache bounds its own size.

| Path | Holds | Used while | `clear-cache` |
| --- | --- | --- | --- |
| `store/v1` | the package store (deviation 1): the extracted files of dists and source clones, and per release the class map scan results of its files (`derived/`) | content-addressed; every import checks a file's size, mode and hash-derived modification time and heals it; a release's index, the same format version (`index`) and archive rules (`archive-rules`); the scan results, the same `classmap-parse` | with `cache-files-dir` (emptied); `--gc` and, once a day, an install prune releases unused for `cache-files-ttl` |
| `p2` | Packagist p2 metadata files from Composer's repo cache, decoded: where each package's versions are in the JSON (a version is decoded from its bytes when read), the expanded version every 16 versions as the versions its values come from, and an index of what the loads read of each version (and of its skeleton); the run that decodes a file builds its index from the versions it scanned and loaded, checking only the others | the same format version (`p2`), and the JSON is byte-identical: the cached file's identity is the one a read that could trust it saw (a timestamp tick old), or else a copy of the JSON compares equal | with `cache-repo-dir`; `--gc` removes what was not written for `cache-ttl` |
| `decoded` | large local JSON files read on most runs (`vendor/composer/installed.json`), decoded; at most 64 | the same format version (`json`), and the JSON is byte-identical | with `cache-dir` |
| `classmap/v1.bin` | the classes found in each file content seen, by SHA-256 and parser settings, and each file's content hash by its identity | the same format version (`classmap-parse`); the content hash, or the file's identity | with `cache-dir` |
| `classmap/records` | a project's class map (one for its dump, one per set of directories its script and plugin class loaders scan) with the identity of every file and directory its scans depended on; at most 128 | the same format version (`classmap-record`) and scans, and every identity unchanged | with `cache-dir` |
| `platform` | php's probed platform (Linux, Windows and macOS), keyed on the php binary, its ini files, the environment that can change what it reports and the files it loaded; at most 64 | the same format version (`probe-cache`) and probe script, all of those unchanged, for 24 hours at most (6 on macOS, whose static walk of what php loaded cannot see what a library loads at runtime) | with `cache-dir` |
| `git-version` | `git --version` (Linux, real process executor only, never at `-vvv`), keyed on the git binary's identity | the same format version (`git-version`), the binary unchanged, for 24 hours at most | with `cache-dir` |
| `root-version` | the root package's version as guessed from git (Linux, real process executor only, never at `-vvv`), one entry per checkout directory, keyed on the git binary's identity, the environment git reads, its global and system configuration files, the owners of the checkout, its top directory and its git directory, and the identities of the repository's packed refs, shallow, graft and configuration files, of every directory under `refs/`, of every worktree's HEAD, `config.worktree`, reftable list and `gitdir` file (`git branch` marks the branches checked out in other worktrees), and in a linked worktree of its `.git` file, its git directory's `commondir` file and per-worktree refs; a submodule, a `.git` file naming a git directory without `commondir`, or a checkout git is pointed at (`GIT_DIR` and the like) is not kept; at most 256 | the same format version (`root-version`) and root package fields the guess reads, all of those unchanged | with `cache-dir` |
| `resolution` | an `update` whose resolution changed nothing in the lock file (no operation, the lock file already holding byte for byte what it would write), by everything it read but the repository metadata: the command line, the `COMPOSER_*` environment, the installer's settings, the root package, the lock file's data, the configuration, the platform packages, the repositories, and the console's verbosity and decoration; with the metadata files each repository read (by identity, or as not found) and the output from the repositories' loading to the lock file's write. Only when every repository is a Composer repository with v2 metadata whose answers its cache keeps (no API request, not degraded), no plugin is registered and the console is below `-v` (whose output times the resolution); at most 64 | the same format version (`resolution`) and key, and every metadata file unchanged: the update sends the conditional requests the loads would, all at once, and each answers 304 (or 404 again) while the cached copy keeps its identity; the update then writes the kept output and goes on to the install from the lock file, building no pool and running no solver | with `cache-repo-dir` |
| `schema/validated` | the SHA-256 of the last 64 documents that validated against Composer's schemas without a finding | the same format version (`schema-memo`) and document | with `cache-dir` |
| `osv` | with `MAESTRO_OSV_ADVISORIES=1` (deviation 9), each package's vulnerability records from osv.dev; at most 1024 | the same format version (`osv`), and querybatch lists exactly the kept vulnerabilities, each with the kept modification time; 30 days at most | with `cache-dir` |
| `opcache` | the opcache file caches of the php processes maestro starts (deviation 12), one directory per project, renewed whenever a php is started with it; at most 8, 30 days unused at most | by php itself: a cached script whose file's timestamp changed is compiled again, and one failing its checksum is not read | with `cache-dir` |
| `cacert` | the embedded CA bundle written out as a file, for what needs a path to one (`CaBundle::getBundledCaBundlePath`) | named by its hash | with `cache-dir` |

### Go runtime settings

When neither `GOGC` nor `GOMEMLIMIT` is set, maestro starts with the
garbage collector off and a 64 MiB memory limit (`cmd/maestro/gc.go`):
most commands finish without collecting at all. A run that reaches the
limit collects once, and from then on runs with Go's defaults (`GOGC=100`,
no limit). An explicit `GOGC` or `GOMEMLIMIT` works as for any Go program
and turns this off.

## Layout

Go packages mirror Composer namespaces. `package` is reserved in Go, so
`Composer\Package` is `internal/pkg`.

| Go package | Ports |
| --- | --- |
| `internal/php` | PHP runtime semantics the port relies on: arrays (ordered maps with PHP key coercion), `json_decode`/`json_encode` (all flags Composer uses), `var_export`, comparisons and sorts (PHP 8, stable), `version_compare`, `strnatcmp`, `+`, `sprintf`, string helpers (`strip_tags`, `levenshtein`, `stripcslashes`, `escapeshellarg`, ...), the path functions (`getcwd`, `realpath`, `dirname`, `basename`, `pathinfo`; the lint forbids Go's `os.Getwd`, `filepath.Abs` and `filepath.EvalSymlinks` elsewhere), and its own PCRE2 10.48-compatible regex engine (internal/php/doc.go says why) |
| `internal/phperr` | an error's PHP previous exception (`Chained`, `PreviousOf`) and the root Composer's sources are reported under (see "Errors") |
| `internal/upstream` | nothing: the Composer release maestro ports, named once ("Following upstream") |
| `internal/semver` | composer/semver |
| `internal/classmap` | composer/class-map-generator |
| `internal/spdx` | composer/spdx-licenses (+ its JSON data) |
| `internal/metadataminifier` | composer/metadata-minifier |
| `internal/console` | the Symfony Console subset Composer uses: input parsing, output formatting/styles/verbosity, tables, progress bar, questions, application help/list |
| `internal/ui` | maestro's own presentation of errors and diagnostics (lipgloss; "Presentation of free output") |
| `internal/io` | Composer\IO |
| `internal/util` | Composer\Util (filesystem, ProcessExecutor, Platform, Url, Zip/Tar, Loop, ...) |
| `internal/util/http` | Composer\Util\{HttpDownloader, RemoteFilesystem, AuthHelper, GitHub, GitLab, Bitbucket, Forgejo, StreamContextFactory, ProxyManager, Http\*}, composer/ca-bundle |
| `internal/util/vcs` | Composer\Util\{Git, Hg, Svn, Perforce} |
| `internal/util/fspath` | Composer\Util\Filesystem's path functions that touch no file (`normalizePath`, `isAbsolutePath`), for the packages below internal/util too |
| `internal/util/fsstate` | nothing: how maestro's own caches (deviation 3) tell a file changed (`ID`, `Stamp`, the racy-timestamp `Margin`), read a file as it was at one moment (`ReadStable`), name entries (`KeyHash`) and replace files atomically (`WriteAtomic`) |
| `internal/json` | Composer\Json + res/*.json schemas |
| `internal/json/jsonlint` | seld/jsonlint |
| `internal/json/jsonschema` | the justinrainbow/json-schema format validators Composer's schema uses |
| `internal/pkg` (+ `loader`, `dumper`, `version`, `archiver`, `comparer`) | Composer\Package |
| `internal/locker` | Composer\Package\Locker |
| `internal/config` | Composer\Config, Composer\Config\* |
| `internal/cache` | Composer\Cache, and where maestro keeps its own files |
| `internal/platform` | Composer\Platform (php/extension detection runs `php` once, cached; on Linux its result is reused across runs while nothing it came from changed) |
| `internal/filter` | Composer\Filter\PlatformRequirementFilter |
| `internal/repository` | Composer\Repository: interfaces, generic repositories, RepositoryManager, RepositorySet |
| `internal/repository/composerrepo` | Composer\Repository\ComposerRepository |
| `internal/repository/vcs` | Composer\Repository\VcsRepository and Vcs\* drivers |
| `internal/resolver` | Composer\DependencyResolver |
| `internal/resolver/operation` | Composer\DependencyResolver\Operation |
| `internal/store` | the per-file content-addressed store (deviation 1) |
| `internal/archive` | native archive extraction (deviation 2) and ArchiveDownloader's choice of package directory |
| `internal/archive/deflate64` | Deflate64 decompression (zip method 9) for it: Go's compress/flate inflater with Deflate64's window, length and distance codes |
| `internal/downloader` | Composer\Downloader: DownloadManager, file/archive/path downloaders |
| `internal/downloader/vcs` | Composer\Downloader\{Git, Hg, Svn, Fossil, Perforce}Downloader |
| `internal/installer` | Composer\Installer\* (namespace) |
| `internal/autoload` | Composer\Autoload |
| `internal/eventdispatcher`, `internal/script` | Composer\EventDispatcher, Composer\Script |
| `internal/plugin` | Composer\Plugin, and the Go side of the plugin runtime |
| `internal/plugin/php` | the PHP shim plugins run in (deviation 5, docs/PLUGINS.md) |
| `internal/plugin/rpc` | maestro's half of the IPC channel to the shim (docs/PLUGINS.md §5.3, §6) |
| `internal/plugin/shimbuild` | what the shim's build tools share: Compiler.php's choice of vendored files |
| `internal/advisory`, `internal/policy`, `internal/filterlist` (+ `source`) | the namespaces of those names |
| `internal/composer` | Composer\Composer, Factory, Installer (the top-level classes) |
| `internal/command` | Composer\Command\*, Composer\Console\Application |
| `internal/switches` | nothing: the environment variables of the opt-in tests and the profiling build ("Test switches", "Profiling") |
| `cmd/maestro` | entry point; also runs as `composer` |

Test-only packages, imported only from `_test.go` files: `internal/testutil`
(shared helpers), `internal/util/processmock` (ProcessExecutorMock),
`internal/util/http/httpmock`, `internal/platform/platformmock`,
`internal/archive/archivetest` (archive corpora, runners for the real
extractors), `internal/command/commandtest` (Composer's TestCase and
ApplicationTester) and `internal/command/errorstest` (the errors oracle).

Lower packages never import higher ones. Where PHP has a circular
reference, break it with an interface in the lower package.

Cycle-breaking decisions already made:

- Repository and downloader types are registered by name, as Composer's
  Factory does with `setRepositoryClass` / `setDownloader`:
  `internal/repository` defines the interfaces, the generic repositories and
  RepositoryManager with a type registry; `internal/repository/composerrepo`
  and `internal/repository/vcs` import it; `internal/composer`'s Factory
  wires them together. The same for `internal/downloader` and
  `internal/downloader/vcs`.
- `RepositorySet` lives in `internal/repository` without its createPool*
  methods; those are functions in `internal/resolver` taking the set.
- `Composer\Package\Locker` is `internal/locker` (it needs repositories).
- Composer\Util\{Git,Hg,Svn,Perforce} are `internal/util/vcs`.

## Conventions

- Each Go file that ports PHP starts its doc/comment with the PHP file(s)
  it ports, e.g. `// Ports src/Composer/Semver/VersionParser.php.`
- Keep PHP names recognisable (`NormalizeVersion` for `normalize`,
  `ParseConstraints`, ...) so the two can be read side by side.
- User-visible strings on the frozen surface (machine-readable output,
  help text, option descriptions, questions, files) are copied exactly,
  including punctuation, spacing and `<info>` tags. On the free surface,
  Composer's text is the default (see "The contract").
- State lives in the object that owns it. Package-level mutable state is
  only a port of a PHP static (`Git::$version`, `ErrorHandler::$io`,
  `ProxyManager`'s instance, `CaBundle`'s caches, ...), which is
  process-wide in Composer too, nested runs from plugins included. A
  knob or observation point a test needs (a limit, a time margin, a
  counter, a callback) is a field of the owning object whose zero value
  is the production behaviour, never a package variable a test assigns.
- A port of public PHP API stays while Go code or a ported test calls it;
  with neither it is deleted, as is any other code nothing reaches
  (`tools/deadcode`, run by `just check` and CI). Plugins never reach Go's
  ports of the libraries the shim vendors (composer/semver,
  spdx-licenses, ...): they get the PHP originals. A helper only tests
  use lives in a `_test.go` file (`export_test.go` for external tests).
- Data that Composer keeps as free-form PHP arrays (extra, scripts,
  autoload, config, raw composer.json) is a `*php.Array`, so key order,
  int/string key coercion and list/object encoding behave as in PHP.
- Concurrency is allowed only where output and side effects stay identical
  and deterministic. Asynchronous work completes in start order where
  Composer's completion order is nondeterministic (`util.Scheduler`).
- Float arithmetic that ports PHP stays unfused: PHP rounds after every
  opcode, but Go may fuse `a - b*c` into one FMA on arm64. Wrap products
  in an explicit `float64(...)` (jsonschema's `fmodNonZero`).
- `date()`, `new DateTime()` and friends use PHP's default time zone,
  `php.DefaultTimezone()` (the user's `date.timezone`, else UTC), never
  Go's local zone.
- Line endings: where Composer or Symfony Console use `PHP_EOL` (every line
  `writeln()` and `write($msg, true)` end, `newLine()`, messages joined
  with it), the port uses `php.EOL`, which is `"\r\n"` on Windows; where
  they write a literal `"\n"`, so does the port. Tests that compare
  captured output with `"\n"` expectations pass it through
  `php.NormalizeEOL` (Symfony's `getDisplay(true)`); tests about a
  `PHP_EOL` site force Windows' with `php.SetEOLForTest(t, "\r\n")`.

### Errors

- Exceptions become Go errors carrying the same information, with
  Composer's message text by default. An error that stands for a PHP
  exception says which (`phperr.Exception`: a `PHPClass()` method, and
  `PHPCode()` when its code is not 0); `phperr.ClassOf` and
  `phperr.InstanceOf` resolve any error, a Go wrapper adding context
  standing for the exception it wraps and a plain Go error for a
  `\RuntimeException`. A `catch (X $e)` is `phperr.InstanceOf(err, X)`,
  which follows PHP's class hierarchy (`internal/phperr`'s class table,
  checked against PHP and against every class the sources name); use
  `errors.As` only to read the fields of a specific Go type.
- Errors that can reach a plugin keep their PHP class: plugins catch
  Composer's exception classes, and docs/PLUGINS.md (D12) maps Go errors
  to them both ways through the same `phperr.ClassOf`; a `$previous`
  exception goes in the type's previous field (`phperr.Chained`, never
  Unwrap, which a test in `internal/phperr` checks). PHP's engine errors
  (TypeError, ValueError, ...) are `php.EngineError`.
- Behaviour never depends on the text of a message maestro words itself
  (free output, reworded at will): what failed travels as data. A
  transport failure carries curl's errno, text and phase
  (`util.TransportError.Curl`: `IsTimeout`, `IsTransferTimeout`,
  `IsResolveFailure`), which hints and retries read where Composer reads
  curl's or PHP's message. Matching text stays only where the text comes
  from outside maestro (a server, git, PHP), with a comment saying so.
- Errors carry no throw site or PHP call stack: rendering is maestro's
  own, so Composer's file and line of a `new` expression, the
  frames of an exception's trace and PHP's TypeError call site (",
  called in X on line N") are not ported. The plugin runtime keeps the
  frames PHP code finds with `debug_backtrace()` (`composer.Runtime`'s
  `PushFrame`, `internal/plugin/frames.go`).

## Tests

1. **Composer's own tests.** Every PHPUnit test in the reference repos
   that covers a ported class has a Go port in the same package,
   named after it (`TestVersionParser_NormalizeSucceeds` for
   `VersionParserTest::testNormalizeSucceeds`), with every data provider
   case. Fixtures (`*.test`, `*.json`, autoload goldens, ...) are copied
   verbatim into the package's `testdata/`, preserving their paths. They are
   MIT licensed; `testdata/LICENSE-composer` carries the notice. A test
   that only asserts free output (an error's exact text or rendering)
   asserts the information it carries instead.
2. **Differential oracle tests.** For pure logic, also generate goldens by
   running the real PHP implementation from `.ref/` with `php` (in the dev
   shell). Generator scripts live in `tools/oracle/<package>/` and write into
   the package's `testdata/`. Goldens are committed, so `go test` needs
   neither php nor the network. A golden over 1 MB is committed gzipped
   (`*.json.gz`, written by the oracle script, read with compress/gzip).
   Oracles compare the frozen surface exactly. The errors oracle
   (`tools/oracle/errors`, `internal/command/errorstest`) compares exit
   codes and stdout exactly and checks that stderr reports the messages of
   Composer's exceptions (or a scenario's listed lines), whitespace-
   insensitively, not how they are rendered. A scenario may also freeze
   files the run leaves (composer.json restored after a failure, a lock
   that must not be written), share a project from `_projects/`, make
   files read-only and answer questions on stdin; see
   `tools/oracle/errors/errors.sh`.
3. **End to end.** `cmd/maestro` tests (`MAESTRO_E2E=1`) run real Composer
   2.11.4 (a pinned phar, downloaded into the test cache with a checksum
   check, never shipped) and maestro on the same projects and compare
   exit codes, frozen output, lock files and vendor trees. They run on
   Linux and on Windows (`.github/workflows/e2e.yml`, weekly and on
   demand), where both tools run natively: junctions are compared by
   target, modes are what the read-only attribute gives, and `"\r\n"`
   endings are compared as they are. The Windows run leaves the xz dist
   out of the dists scenario: Composer extracts it with whatever `tar`
   PATH finds, there Git for Windows' GNU tar, which takes the drive
   letter of an absolute path for a remote host.

Every command maestro registers (aliases and hidden commands included;
plugin commands are out of scope) has at least one **positive** test (a
representative input succeeds; the test asserts the frozen surface) and
one **negative** test (bad input or an unmet precondition; the test asserts
the exit code, the stream and the essential message). The guard
`TestEveryCommandHasPositiveAndNegativeTests` enforces it from the table
in `internal/command/coverage_test.go`, one entry per command:

- The command is named by its constructor (`cover(command.NewShowCommand,
  ...)`); its aliases and every registered name are read from the
  Application, never listed.
- Tests are `Positive(...)` or `Negative(...)` of `Go(TestX)` (the test
  function itself, so a rename breaks the build) or `E2E(scenario, args...)`
  (checked against the literal steps of `cmd/maestro`'s scenarios, and
  that the step runs the command).
- Errors-oracle scenarios (`testdata/errors`) are not listed: each counts
  for the command its `args` run, positive when Composer exited 0 and
  negative otherwise.
- A command lacking a kind carries `Pending: <issue>`, its "Tests:
  <command>" issue (label `testing`). The guard fails on a registered
  command without an entry, an entry for no command, a command lacking a
  kind and not pending, and a pending command that has both kinds: remove
  `Pending` in the change that completes the coverage. A command Composer
  adds upstream gets both kinds of test with its port.

Tests must pass on every CI machine, not just the one that recorded them:

- Compare realpath()ed paths with `testutil.RealTempDir` (on macOS /var is
  /private/var).
- Goldens name no machine: an oracle writes placeholders for the paths of
  the machine it runs on (`/home/user`, `/home/oracle`; see
  `tools/oracle/php/preg_anonymize.php`) and leaves PHP's TypeError call
  sites out. The errors oracle normalises Composer's runs and maestro's
  with one definition, `testutil.NormalizeOracle` (errors.sh runs it as
  `tools/oracle/errors/normalize`), which also replaces the CA bundle,
  php.ini files, archive tools and php details the machine has.
  `TestTestdataNamesNoMachine` (`internal/testutil`) fails on a home
  directory or an installed package's path (`/nix/store/...`, Homebrew's)
  in any testdata.
- Goldens describe no machine's PHP either. What Composer reads of the
  PHP and machine running it is pinned in `tools/oracle/environment.php`,
  whose functions and constants stand in for the ones Composer names
  unqualified from its namespaces: the loaded extensions and php.ini files
  of the resolver's problem messages (`extension_loaded()`,
  `php_ini_loaded_file()`, `php_ini_scanned_files()`), the PHP version
  `VersionSelector` recommends `ext-` requirements by, `PHP_OS` for
  `Factory`'s cache directory, and the order `Comparer` lists a directory
  in (byte order, not the filesystem's). `Factory::useXdg()` looks for
  `/etc/xdg` through a callable string, which no namespace intercepts, so
  `tools/oracle/config/factory.php` runs its directory cases with file
  access confined to the checkout and its scratch directory, where
  `/etc/xdg` does not exist. A script fails the recording when Composer
  never read what it pins. The goldens record the pinned values the Go
  tests need: `solve.json` the extension and php.ini lists, `version.json`
  the PHP version, `factory.json` `etcXdg`.
- Where each oracle is recorded (all from the repository root):

  | Recorded in | Oracles (`tools/oracle/...`) | Why |
  | --- | --- | --- |
  | the dev container (`just shell`) or the flake's dev shell: both write the same bytes | `advisory`, `autoload`, `classmap/{corpus,files,helpers,random}.php`, `command/help.sh`, `composerrepo`, `config/*`, `console/*` but `descriptor.php`, `http`, `installer`, `json/*`, `phperr`, `plugin`, `pkg/{comparer,pkg,providers,version}.php`, `repository/*`, `resolver/solve.php`, `semver/*`, `spdx`, `util/*` | they read nothing of the PHP running them but what `environment.php` pins |
  | the flake's dev shell | `php/*` (`funcs`, `values`, `preg_*`), `command/{mbwidth,reltime}.php`, `pkg/{datetime,datetime_abbr,loader}.php`, `console/descriptor.php`, `archiver` | their subject is the PHP build itself, which `flake.lock` pins and the dev image (`php:8.4-cli`) does not: PCRE2 (the image's PHP bundles 10.44, the flake's links 10.48), timelib and mbstring tables, libxml2's serialisation behind the XML descriptor, the bz2 extension (the flake's PHP has none, and the archiver test expects "Can not compress to tar.bz2 format") and the zlib and libzip encoders. They reach it through internal classes (`DOMDocument`, `PharData`, `DateTime`) and the extensions' libraries, which no namespace replaces. `pkg/datetime.php` and `pkg/loader.php` also record the moment they ran, which the Go tests replay. |
  | the flake's dev shell, with several PHP builds | `platform/generate.sh` | records what the platform probe sees in each build, on purpose |
  | Docker, one `php:<version>-cli` image per PHP version | `classmap/versions.sh` | each PHP version's tokenizer is the subject |
  | the flake's dev shell, with the network | `resolver/record.php` (its platform is fixed in `resolver/common.php`), `php/preg_capture.sh` | they download packages and dev dependencies |
  | the flake's dev shell | `errors/errors.sh` | it runs Composer and maestro; `testutil.NormalizeOracle` replaces the php details of the machine |

  `classmap/generate.php` follows the directory order of the checkout it
  scans (Symfony Finder in class-map-generator), so its class maps come out
  in another order from another clone; the Go test does not depend on it.
- Where Composer follows readdir order, maestro does too
  (`util.ReadDirOrder`). Tests compare such results without depending on
  order, or build fixtures whose order is fixed. The live PHP oracles stay
  exact.
- Differential archive tests need the reference extractors: Info-ZIP UnZip
  6.00 (`archivetest.NeedInfoZip`) and GNU tar (`archivetest.NeedGNUTar`).
  They skip with a message when these are missing.
- Tests that need a progress bar clear `CI` (`t.Setenv("CI", "")`), because
  GitHub Actions sets it.
- Process-wide caches (the git/svn versions in `internal/util/vcs`) are
  pinned with `vcs.SetVersion`/`vcs.SetSvnVersion` and reset in
  `t.Cleanup`. Tests that do this must not run in parallel.

Tests, vet and lint run in the dev container (`compose.yaml`, one profile
per task), so a run depends on nothing of the machine it runs on (user,
home directory, umask, locale, php, unzip, tar, caches) and leaves nothing
on it. The justfile drives it: `just test` (with `MAESTRO_PHP_TESTS=1`;
arguments go to `go test`, e.g. `just test ./internal/config -run X`),
`just vet`, `just lint`, `just deadcode`, `just tidy-check`, `just build`,
`just check` (vet, lint, deadcode, tidy-check, test, build),
`just test-race`, `just e2e` and `just shell`. Other tools run in the
flake's dev shell (`nix develop -c bash -c '...'` from the repo root);
"Where each oracle is recorded" above says where the oracles run. CI
(`.github/workflows/ci.yml`) runs the tests on Linux, and on Windows in
shards, and vets and builds for macOS.

### Test switches

Environment variables a developer or CI sets for tests that are off by
default, and for the inputs they take. `internal/switches` declares them
all; its tests fail when this section and the code disagree. A switch
that turns something on takes `1`; any other value, or none, leaves it
off.

| Variable | Does |
| --- | --- |
| `MAESTRO_PHP_TESTS=1` | runs the tests that run `php`: scripts, plugins, platform detection (the dev container and CI set it) |
| `MAESTRO_E2E=1` | runs the end-to-end comparison with Composer (`cmd/maestro`) and the functional fixtures (`cmd/maestro`, `internal/command`); they need php, git, unzip and the network, and are slow |
| `MAESTRO_REQUIRE_REF=1` | fails the tests that read Composer's sources in `.ref/` ("Reference sources") when they are missing (CI's test job sets it); without it they skip |
| `MAESTRO_NETWORK_TESTS=1` | runs the tests that install real packages from GitHub (`internal/command`'s status test) |
| `MAESTRO_ORACLE_LIVE=1` | runs the classmap oracles against the PHP implementation live instead of the goldens |
| `MAESTRO_PERF_BUDGETS=1` | fails the plugin runtime's timing tests when a timing misses its budget (docs/PLUGINS.md §5.16); without it they only log it, as wall time depends on machine load. Set it on a quiet machine |
| `MAESTRO_SYSCALL_BUDGETS=1` | runs the tests that count, under `strace -f -c`, the system calls an install into an empty package store makes per package file (`internal/store`), and fails one that exceeds its budget; they skip without `strace` (Linux) |
| `MAESTRO_UPDATE_FORMATS=1` | has `TestOwnFormats` (`internal/cache`) record in `internal/cache/testdata/formats.txt` the fingerprint of a cache format version not recorded yet ("maestro's own caches"); it never changes a recorded one |
| `MAESTRO_UPDATE_LOGO=1` | has `TestLogoSVG` (`internal/ui`) redraw `docs/assets/maestro-logo.svg`, the README's logo, from the console's wordmark and colours; without it the test fails when the two differ (`just logo`) |
| `MAESTRO_VERIFY_RESOLUTION_CACHE=1` | has an `update` whose resolution was kept ("maestro's own caches", `resolution`) resolve anyway, and fail when the resolution changes the lock file or its output differs from the kept one; run the end-to-end suite with it to check the cache's key |

With `MAESTRO_E2E=1`:

| Variable | Does |
| --- | --- |
| `MAESTRO_E2E_BIN=<file>` | the maestro binary to compare; default: one built from the tree |
| `MAESTRO_E2E_KEEP=<dir>` | runs the scenarios in `<dir>` and keeps each tool's project, caches and output there; default: a temporary directory, removed as each scenario ends |
| `MAESTRO_E2E_WARM=0` | runs only the cold phase (empty caches); default: cold, then warm (a fresh project on the caches and store the cold phase left) |
| `MAESTRO_E2E_PLUGINS=<a,b,...>` | runs only the named plugin scenarios (`TestE2EPlugins`); the others skip |
| `MAESTRO_E2E_REPORT=<file>` | writes `TestE2E`'s wall-time table (docs/BENCHMARKS.md) to `<file>` |
| `MAESTRO_E2E_PRIVATE_APP=<dir>` | the checkout of a private Laravel application, with its composer.lock, for the `private-app` scenario and docs/BENCHMARKS.md's private-app rows; without it that scenario skips |

Test inputs:

| Variable | Does |
| --- | --- |
| `MAESTRO_ORACLE_SEED=<n>`, `MAESTRO_ORACLE_COUNT=<n>` | the seed (default 42) and number of cases (default 50000) of the live classmap random oracle |
| `MAESTRO_ORACLE_VERSIONS=<dir>` | a set `tools/oracle/classmap/versions.sh` wrote, for the classmap versions oracle; default: the committed `testdata/oracle` |
| `MAESTRO_TEST_DISTS=<dir>` | the real dists `go run ./tools/fetchdists` fetched, for the store's differential test; default: `maestro-test-dists` in the user cache directory, and the test skips when it is empty |
| `MAESTRO_TEST_UNZIP=<file>`, `MAESTRO_TEST_TAR=<file>` | the reference `unzip` and `tar` the archive tests compare with; default: `unzip`, and `tar` then `gtar`, from PATH |
| `MAESTRO_P2_DIRS=<path list>` | more directories of cached Packagist `provider-*.json` files the decoded metadata cache's test checks, besides Composer's cache directories |

### Profiling

A binary built with `go build -tags maestro_profile ./cmd/maestro` (never a
release) writes profiles of its run to the files these name;
docs/BENCHMARKS.md shows what they found.

| Variable | Writes |
| --- | --- |
| `MAESTRO_CPUPROFILE=<file>` | a CPU profile (`go tool pprof`) |
| `MAESTRO_MEMPROFILE=<file>` | an allocation profile, sampled every 4 KiB, when the run ends (`go tool pprof`) |
| `MAESTRO_TRACE=<file>` | an execution trace (`go tool trace`) |

`tools/pgo/collect.sh` (`just pgo`) uses such a binary to regenerate
cmd/maestro/default.pgo, the profile every `go build` of ./cmd/maestro
optimises with (docs/BENCHMARKS.md).

## Tools

| Tool | Does |
| --- | --- |
| `tools/oracle/<package>` | generates the goldens of differential tests from `.ref/` |
| `tools/shimvendor` | vendors the PHP libraries Composer's phar ships into the shim (`internal/plugin/php/lib`) |
| `tools/shimgen` | generates the shim's API-parity stubs and golden, and records its mirrored method bodies, from Composer's `src/` |
| `tools/shimlines` | checks the shim's `@line` annotations against Composer's `src/` (`just shim-lines`) |
| `tools/fetchdists` | downloads real dist archives for the store's differential test |
| `tools/deadcode` | fails on functions nothing reaches (`just deadcode`, CI) |
| `tools/tidycheck` | fails when `go mod tidy` would change go.mod or go.sum (`just tidy-check`, CI) |
| `tools/pgo` | regenerates cmd/maestro/default.pgo, the profile-guided optimisation profile (`just pgo`) |
| `tools/upstream` | reads and bumps the Composer release maestro ports; checks its sources out into `.ref/` (`just ref`, CI); opens its issues and bump PRs ("Following upstream") |

## Regular expressions

Use `internal/php`'s `Compile`/`MustCompile` and the `Preg*` functions with
Composer's patterns pasted verbatim. It is a PCRE2-compatible engine
(recursion, subroutines and all); don't use `regexp` or regexp2 for ported
patterns. regexp2 is a dependency only for a test that cross-checks
semver's hand-written matchers (`internal/semver/regex_test.go`).

A match can fail (backtrack or recursion limit, bad UTF-8 under `/u`), and
many simple-looking patterns do on subjects well under 1 MB:
`(.+?)\s*$` fails at about 10 KB of whitespace, and globs turned into
`.*.*.*c` fail at about 150 bytes. What happens next depends on how the
PHP calls it:

- `Composer\Pcre\Preg::*` throws PcreException (a RuntimeException).
  Return the `*php.PcreError` up the stack, as far as PHP lets it travel
  (check for `catch (\Exception)`/`catch (\RuntimeException)` on the way).
- Bare `preg_*` returns false/null (preg_grep: the entries collected so
  far). Do what the PHP caller does with that: `!preg_match` is true, and
  preg_replace's null concatenates as "".
- Ignore the error (`_`) only where the pattern provably cannot fail:
  bounded work per start position (a single character class, an anchored
  fixed-length prefix, possessive quantifiers before a disjoint literal)
  or a subject bounded far below the limit. Say why in a comment at the
  site. Helpers that panic or swallow errors must not wrap patterns that
  can fail.
- `util.SanitizeURL` (only used to build messages) returns "" where Preg
  would throw. Anything that derives more than a message from a URL (cache
  directory names) uses `util.SanitizeURLChecked`.

## Dependencies

- Add one with `go get module@version`.
- Before pushing, `go mod tidy` must leave go.mod and go.sum unchanged.
  `tools/tidycheck/check.sh` checks that without rewriting anything
  (`go mod tidy -diff`); CI's lint job, `just tidy-check` and `just check`
  all run it. When it reports a diff, run `go mod tidy` once and commit the
  result.
