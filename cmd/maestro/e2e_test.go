// The end-to-end comparison with real Composer (docs/PORTING.md, Tests §3):
// every scenario (e2e_scenarios_test.go) runs once with the official
// composer.phar of the release maestro ports (internal/upstream) and once
// with maestro, from a cold cache and store and again from the warm ones
// the cold run left, and each step must give
// the same exit code, stdout, stderr and files, except how errors are
// rendered (free, docs/PORTING.md "The contract").
//
// Both tools run a scenario in the same directory (one after the other; the
// first run's directory is renamed away), with the same environment apart
// from separate COMPOSER_HOME/COMPOSER_CACHE_DIR/MAESTRO_CACHE_DIR
// directories that also sit at the same paths, so absolute paths need no
// normalisation. COMPOSER_TEST_SUITE=1 is set for both: it is the only
// switch Composer has for its cache garbage collection (Cache::gcIsNecessary,
// otherwise a 1 in 51 draw per run, which removes cached files and prints
// "Running cache garbage collection" at -vv), and it has no other effect.
// What is compared after every step:
//
//   - the exit code;
//   - stdout and stderr, after the normalisations below; where Composer
//     rendered an exception on stderr, its rendering is compared by the
//     messages it reports, and its deprecation notices by their texts
//     (compareStderr);
//   - every file under the scenario root except the two caches: the project
//     (composer.json, composer.lock byte for byte, the whole vendor/ tree,
//     files scripts wrote), COMPOSER_HOME and any other directory a step
//     wrote (create-project targets, repositories). Paths, types, permission
//     bits, symlink targets and file contents are compared; mtimes are not
//     (deviation 1).
//
// Normalisations (the only ones):
//
//   - Progress bars: Composer redraws a non-decorated progress bar at most
//     every 100 ms (Loop::wait), so the intermediate "n/N [===>   ]" lines
//     depend on timing, and so does N when processes are involved: a
//     process (rm -rf, unzip) that already exited when Loop::wait first
//     counts the active jobs is not counted, and when none is left the bar
//     has no maximum ("    0 [>---]    0 [->--]"). A run of progress bar
//     lines of either form (with the elapsed time at -v) becomes one
//     "<progress bar>" line.
//   - Git working copies (any .git directory, from --prefer-source and vcs
//     downloads): their index, logs, packed refs and object store hold
//     timestamps and pack layouts, so a .git directory is compared as the
//     checked-out commit, the current branch and the remotes' URLs.
//   - The name of a dist's temporary file in messages
//     (vendor/composer/tmp-<md5 including spl_object_hash()>).
//   - Durations printed at -vv ("... completed in 0.003 seconds") and -vvv
//     ("Built pool in 0.00046s").
//   - The "Maestro version X" line `--version` adds on stderr (maestro's
//     own build, cmd/maestro/main.go).
//   - The script each tool runs as, Composer's phar or maestro's binary
//     (maestroScript), by path and by basename (normalizeScript): help
//     texts and the completion script name it.
//   - The banner of `list` and a bare run (Composer's logo and long
//     version, maestro's logo and version; docs/PORTING.md deviation 8),
//     at the start of the output only: the command list and options after
//     it are compared.
//   - maestro's own commands (raise) where list, help and the completion
//     of command names describe them, in every format, styled or not
//     (withoutOwnCommands; docs/PORTING.md deviation 10): `list
//     --format=json` without them is decoded and encoded again, and
//     everything else they show is compared with Composer's.
//   - The shells completion supports, where list, help and completion's
//     errors name them: maestro's (bash and zsh) are written as Composer's
//     (console.WithComposerCompletionShells; docs/PORTING.md deviation 11).
//   - The random APCu prefix in vendor/composer/autoload_real.php
//     (dump-autoload --apcu without --apcu-prefix: bin2hex(random_bytes(10))).
//   - Scenario-specific ones, each documented at its step (normalize):
//     fund's package order (normalizeFund) and diagnose's phar-only checks,
//     its maestro version line and binary path (normalizeDiagnose).
//   - A decorated free text report (a step's freeText): compared without
//     escape sequences, after checking that maestro's keeps every one of
//     Composer's in order, so it only adds colour (colourOnly).
//   - An empty vendor/bin that Composer leaves behind and maestro doesn't
//     create (emptyBinDirs; deviation 7 in docs/PORTING.md).
//
// It needs php, git, unzip and the network, so it only runs with
// MAESTRO_E2E=1. Knobs: MAESTRO_E2E_BIN (a prebuilt maestro instead of
// building this package), MAESTRO_E2E_KEEP=<dir> (keep each scenario's
// directories there), MAESTRO_E2E_REPORT=<file> (write the speed table as
// Markdown), MAESTRO_E2E_PRIVATE_APP (a private application's checkout;
// its scenario is skipped when unset), MAESTRO_E2E_WARM=0
// (skip the warm runs). Both tools run without credentials, the caller's
// COMPOSER_AUTH included (e2eEnv): GitHub does not count dist zipballs
// against its API rate limit, and the scenarios run third-party plugins.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stubbedev/maestro/internal/command/commandtest"
	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/switches"
	"github.com/stubbedev/maestro/internal/testutil"
	"github.com/stubbedev/maestro/internal/upstream"
)

// The official composer.phar of the release maestro ports and its pinned
// sha256 (internal/upstream).
const (
	composerPharURL    = "https://getcomposer.org/download/" + upstream.ComposerVersion + "/composer.phar"
	composerPharSHA256 = upstream.ComposerPharSHA256
)

// step is one command run in a scenario.
type step struct {
	args []string
	// dir is the working directory relative to the scenario root
	// (default "project").
	dir string
	// env is added to the environment.
	env []string
	// stdin is fed to the process (nothing by default).
	stdin string
	// setup runs before the step in both tools' runs (edits a file, adds a
	// commit to a repository, ...).
	setup func(t *testing.T, root string)
	// normalize is applied to stdout and stderr of both tools on top of
	// the global normalisations; each use says why.
	normalize func(string) string
	// normalizeTree adjusts Composer's and maestro's file trees before
	// they are compared; each use says why.
	normalizeTree func(composer, maestro map[string]entry)
	// coldOnly restricts the step to the cold phase.
	coldOnly bool
	// mustSucceed marks a step the later ones build on (a real-world
	// project's create-project and install): Composer failing it means the
	// environment cannot run the scenario (a missing PHP extension, the
	// network), which is reported as such instead of as the differences
	// the later steps then show.
	mustSucceed bool
	// leaves are files Composer's run must leave after the step, by path
	// under the scenario root: the effect of a script or plugin that
	// reports its own failure and exits 0, without which the tools would
	// agree on the failure. maestro's follow from the compared trees.
	leaves map[string]string
	// freeText marks a decorated text report on stdout (docs/PORTING.md
	// "Reports for people, colour only"), which maestro may colour more
	// than Composer: compared without escape sequences, and Composer's
	// escape sequences must all be in maestro's, in order (colourOnly).
	freeText bool
}

// scenario is a fixture project and the steps run in it.
type scenario struct {
	name string
	// fixture is a directory under testdata/e2e copied to <root>/project
	// ("" = an empty project directory). "@ROOT@" in its files is replaced
	// by the scenario root.
	fixture string
	// setup prepares the scenario root (repositories, archives, a fixture
	// built at run time) after the fixture was copied.
	setup func(t *testing.T, root string)
	steps []step
	// skip returns a reason to skip the scenario ("" = run it).
	skip func() string
}

// stepResult is what a step produced.
type stepResult struct {
	code   int
	stdout string
	stderr string
	tree   map[string]entry
	dur    time.Duration
}

// timing is a scenario's wall time per tool and phase.
type timing struct {
	scenario string
	times    map[string]time.Duration // "composer cold", "maestro warm", ...
}

func TestE2E(t *testing.T) {
	if !switches.On(switches.E2E) {
		t.Skip("set MAESTRO_E2E=1 to compare maestro with Composer " + upstream.ComposerVersion + " (php, git, unzip and the network)")
	}

	requireTools(t)

	tools := e2eTools(t)

	base := t.TempDir()
	if keep := os.Getenv(switches.E2EKeep); keep != "" {
		base = keep
		if err := os.MkdirAll(base, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	phases := []string{"cold", "warm"}
	if os.Getenv(switches.E2EWarm) == "0" {
		phases = phases[:1]
	}

	var timings []timing

	for _, sc := range scenarios() {
		t.Run(sc.name, func(t *testing.T) {
			if sc.skip != nil {
				if reason := sc.skip(); reason != "" {
					t.Skip(reason)
				}
			}

			dir := filepath.Join(base, sc.name)
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}

			tm := timing{scenario: sc.name, times: map[string]time.Duration{}}

			for _, phase := range phases {
				results := map[string][]stepResult{}

				for _, tool := range []string{"composer", "maestro"} {
					res, total := runScenario(t, sc, dir, tool, tools[tool], phase)
					results[tool] = res
					tm.times[tool+" "+phase] = total
				}

				compareResults(t, sc, phase, results["composer"], results["maestro"])
			}

			timings = append(timings, tm)
			t.Logf("%s: %s", sc.name, formatTimes(tm))
		})
	}

	report := speedReport(timings, phases)
	t.Log("\n" + report)

	if path := os.Getenv(switches.E2EReport); path != "" {
		if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
			t.Error(err)
		}
	}
}

// requireTools fails the test when a tool the scenarios need is missing:
// php, git, and unzip, which Composer's ZipDownloader prefers to
// ZipArchive on Unix (on Windows it tries 7-Zip first and falls back to
// ZipArchive, so unzip is optional there).
func requireTools(t *testing.T) {
	t.Helper()

	tools := []string{"php", "git"}
	if runtime.GOOS != "windows" {
		tools = append(tools, "unzip")
	}

	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required: %v", tool, err)
		}
	}
}

// composerPhar returns the checksum-verified composer.phar, downloading it
// into the user cache directory once.
func composerPhar(t *testing.T) string {
	t.Helper()

	cacheDir, err := os.UserCacheDir()
	if err != nil {
		cacheDir = os.TempDir()
	}

	dir := filepath.Join(cacheDir, "maestro-e2e")
	path := filepath.Join(dir, "composer-"+upstream.ComposerVersion+".phar")

	if sum, err := fileSHA256(path); err == nil && sum == composerPharSHA256 {
		return path
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(composerPharURL) //nolint:noctx // a test download
	if err != nil {
		t.Fatalf("downloading composer.phar: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("downloading composer.phar: %s", resp.Status)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != composerPharSHA256 {
		t.Fatalf("composer.phar has sha256 %x, want %s", sum, composerPharSHA256)
	}

	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	return path
}

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:]), nil
}

// maestroScript is the name maestro runs as in the end-to-end tests, one
// that nothing else in the outputs contains ("maestro" is the vendor of
// fixture packages), so that normalizeScript can replace it where help
// texts and the completion script name the running script.
const maestroScript = "e2e-maestro"

// e2eTools is how each tool runs: Composer's phar with php, and maestro
// (built from this package, or MAESTRO_E2E_BIN) as maestroScript.
func e2eTools(t *testing.T) map[string][]string {
	t.Helper()

	phar := composerPhar(t)
	bin := filepath.Join(t.TempDir(), maestroScript+exeSuffix)

	if prebuilt := os.Getenv(switches.E2EBin); prebuilt != "" {
		data, err := os.ReadFile(prebuilt)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(bin, data, 0o755); err != nil {
			t.Fatal(err)
		}
	} else if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building maestro: %v\n%s", err, out)
	}

	return map[string][]string{
		"composer": {"php", phar},
		"maestro":  {bin},
	}
}

// runScenario runs every step of sc with one tool in <dir>/run and, with
// MAESTRO_E2E_KEEP, moves the result to <dir>/<tool>-<phase> (else it is
// removed once snapshotted). The cold phase starts with empty caches; the
// warm phase starts a fresh project with the caches (and the store) the
// cold phase left. dir is removed when the (sub)test t ends, unless
// MAESTRO_E2E_KEEP is set: real-world scenarios hold several vendor trees
// and caches, which must not pile up in the temporary directory.
func runScenario(t *testing.T, sc scenario, dir, tool string, cmd []string, phase string) ([]stepResult, time.Duration) {
	t.Helper()

	keep := os.Getenv(switches.E2EKeep) != ""
	if !keep {
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}

	root := filepath.Join(dir, "run")
	caches := filepath.Join(dir, tool+"-caches")

	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	for _, d := range []string{"home", "userhome", "cache", "mcache"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if phase == "warm" {
		for _, d := range []string{"cache", "mcache"} {
			if err := os.RemoveAll(filepath.Join(root, d)); err != nil {
				t.Fatal(err)
			}

			if err := os.Rename(filepath.Join(caches, d), filepath.Join(root, d)); err != nil {
				t.Fatal(err)
			}
		}
	}

	project := filepath.Join(root, "project")
	if sc.fixture != "" {
		copyFixture(t, filepath.Join("testdata", "e2e", sc.fixture), project, root)
	} else if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}

	if sc.setup != nil {
		sc.setup(t, root)
	}

	env := e2eEnv(root)

	var (
		results []stepResult
		total   time.Duration
	)

	for _, s := range sc.steps {
		if s.coldOnly && phase != "cold" {
			continue
		}

		if s.setup != nil {
			s.setup(t, root)
		}

		r := runStep(t, root, env, cmd, s)
		total += r.dur
		r.tree = snapshot(t, root)
		results = append(results, r)
	}

	// keep the caches for the warm phase and the run for inspection
	if err := os.RemoveAll(caches); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(caches, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, d := range []string{"cache", "mcache"} {
		if err := os.Rename(filepath.Join(root, d), filepath.Join(caches, d)); err != nil {
			t.Fatal(err)
		}
	}

	if !keep {
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}

		return results, total
	}

	done := filepath.Join(dir, tool+"-"+phase)
	if err := os.RemoveAll(done); err != nil {
		t.Fatal(err)
	}

	if err := os.RemoveAll(done + ".log"); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(root, done); err != nil {
		t.Fatal(err)
	}

	// the outputs, for inspection next to the run
	logs := done + ".log"
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}

	for i, r := range results {
		name := filepath.Join(logs, fmt.Sprintf("step%d", i+1))
		_ = os.WriteFile(name+".stdout", []byte(r.stdout), 0o644)
		_ = os.WriteFile(name+".stderr", []byte(r.stderr), 0o644)
		_ = os.WriteFile(name+".code", []byte(fmt.Sprintln(r.code)), 0o644)
	}

	return results, total
}

// e2eEnv is the environment both tools run with: the caller's, without
// anything that configures Composer or maestro (COMPOSER_AUTH's credentials
// too), plus per-run homes and caches and the caller's
// MAESTRO_VERIFY_RESOLUTION_CACHE.
func e2eEnv(root string) []string {
	var env []string

	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")

		if strings.HasPrefix(name, "COMPOSER") || strings.HasPrefix(name, "MAESTRO") ||
			strings.HasPrefix(name, "XDG_") || name == "HOME" || name == "COLUMNS" || name == "LINES" ||
			strings.HasPrefix(name, "GIT_") || name == "SHELL_VERBOSITY" ||
			// Git for Windows' bash sets MSYSTEM=MINGW64, which makes
			// StreamOutput::hasColorSupport() decorate pipes; the steps
			// compare plain output as on Unix (and --ansi where they ask).
			strings.EqualFold(name, "MSYSTEM") {
			continue
		}

		env = append(env, kv)
	}

	return append(env,
		"HOME="+filepath.Join(root, "userhome"),
		"COMPOSER_HOME="+filepath.Join(root, "home"),
		"COMPOSER_CACHE_DIR="+filepath.Join(root, "cache"),
		"MAESTRO_CACHE_DIR="+filepath.Join(root, "mcache"),
		"COMPOSER_NO_INTERACTION=1",
		"COMPOSER_TEST_SUITE=1",
		"COLUMNS=120",
		"GIT_CONFIG_NOSYSTEM=1",
		switches.VerifyResolutionCache+"="+os.Getenv(switches.VerifyResolutionCache),
	)
}

func runStep(t *testing.T, root string, env, cmd []string, s step) stepResult {
	t.Helper()

	dir := filepath.Join(root, "project")
	if s.dir != "" {
		dir = filepath.Join(root, s.dir)
	}

	args := make([]string, 0, len(cmd)+len(s.args))
	args = append(args, cmd[1:]...)

	for _, a := range s.args {
		args = append(args, strings.ReplaceAll(a, "@ROOT@", rootPath(root)))
	}

	c := exec.Command(cmd[0], args...)
	c.Dir = dir
	c.Env = append(slices.Clone(env), s.env...)
	c.Stdin = strings.NewReader(s.stdin)

	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr

	start := time.Now()
	err := c.Run()
	dur := time.Since(start)

	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError) //nolint:errorlint // exec returns it unwrapped
		if !ok {
			t.Fatalf("running %v: %v", args, err)
		}

		code = ee.ExitCode()
	}

	script := cmd[len(cmd)-1]

	return stepResult{code: code, stdout: normalizeScript(stdout.String(), script), stderr: normalizeScript(stderr.String(), script), dur: dur}
}

// rootPath is what @ROOT@ stands for in fixtures and arguments: the
// scenario root with forward slashes, as composer.json files and JSON
// arguments can hold it (Windows' backslashes would be JSON escapes;
// Composer takes either separator there).
func rootPath(root string) string { return filepath.ToSlash(root) }

// copyFixture copies a fixture directory, replacing @ROOT@ in its files.
func copyFixture(t *testing.T, src, dst, root string) {
	t.Helper()

	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)

		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		data = bytes.ReplaceAll(data, []byte("@ROOT@"), []byte(rootPath(root)))

		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

// compareResults reports every difference between Composer's and
// maestro's steps.
func compareResults(t *testing.T, sc scenario, phase string, want, got []stepResult) {
	t.Helper()

	steps := make([]step, 0, len(sc.steps))
	for _, s := range sc.steps {
		if !s.coldOnly || phase == "cold" {
			steps = append(steps, s)
		}
	}

	for i, s := range steps {
		w, g := want[i], got[i]
		label := fmt.Sprintf("[%s] step %d `composer %s`", phase, i+1, strings.Join(s.args, " "))

		if s.mustSucceed && w.code != 0 {
			t.Errorf("%s: Composer itself failed (exit code %d), so the scenario cannot run here:\n%s", label, w.code, w.stderr)
		}

		for _, path := range slices.Sorted(maps.Keys(s.leaves)) {
			if left := w.tree[path].text; left != s.leaves[path] {
				t.Errorf("%s: Composer left %s as %q, want %q:\n%s%s", label, path, left, s.leaves[path], w.stdout, w.stderr)
			}
		}

		if w.code != g.code {
			t.Errorf("%s: exit code %d, Composer's %d", label, g.code, w.code)
		}

		norm := func(s string) string { return s }
		if s.normalize != nil {
			norm = s.normalize
		}

		wantOut, gotOut := norm(normalizeOutput(w.stdout)), norm(normalizeOutput(g.stdout))
		if s.freeText {
			if missing := colourOnly(wantOut, gotOut); missing != "" {
				t.Errorf("%s: stdout lacks Composer's escape sequence %q at its place", label, missing)
			}
			wantOut, gotOut = escapeRe.ReplaceAllString(wantOut, ""), escapeRe.ReplaceAllString(gotOut, "")
		}
		if d := textDiff(wantOut, gotOut); d != "" {
			t.Errorf("%s: stdout differs (- Composer, + maestro):\n%s", label, d)
		}

		compareStderr(t, label, norm(normalizeOutput(w.stderr)), norm(normalizeOutput(g.stderr)))

		emptyBinDirs(w.tree, g.tree)

		if s.normalizeTree != nil {
			s.normalizeTree(w.tree, g.tree)
		}

		if d := compareTrees(w.tree, g.tree); d != "" {
			t.Errorf("%s: files differ:\n%s", label, d)
		}
	}
}

// escapeRe matches an SGR sequence or an OSC 8 hyperlink's start or end.
var escapeRe = regexp.MustCompile("\x1b\\[[0-9;]*m|\x1b\\]8;[^\x1b\a]*(?:\x1b\\\\|\a)")

// colourOnly checks that got, maestro's decorated report, keeps every
// escape sequence of want, Composer's, in order, so it only adds colour
// to Composer's; it returns the first one missing, or "".
func colourOnly(want, got string) string {
	gotSeqs := escapeRe.FindAllString(got, -1)
	j := 0
	for _, seq := range escapeRe.FindAllString(want, -1) {
		for j < len(gotSeqs) && gotSeqs[j] != seq {
			j++
		}
		if j == len(gotSeqs) {
			return seq
		}
		j++
	}

	return ""
}

// compareStderr compares a step's stderr. How errors are rendered is free
// (docs/PORTING.md "The contract"): where Composer rendered an
// exception, what it wrote before the rendering must start maestro's stderr
// as it is, and the rendering must report the messages of Composer's
// exception and its previous ones (testutil.ErrorRendering, compared
// without whitespace); the boxes, classes, "In File.php line N:" headings,
// "Exception trace:" stacks and the command synopsis after them are not
// compared. The hints Composer writes just before the rendering
// (composerHints) are part of maestro's error, as many "Hint: " lines in
// maestro's wording, which keep the links Composer's hints give.
// Deprecation notices are free as well: each one Composer
// printed (and its note that more were hidden) must be reported by a line
// of maestro's (testutil.ComposerNotices, RemoveNotices), in the same
// order; their locations and stack traces are not compared. Any other
// stderr is compared as it is.
func compareStderr(t *testing.T, label, want, got string) {
	t.Helper()

	notices, want := testutil.ComposerNotices(want)
	got, missing := testutil.RemoveNotices(got, notices)
	for _, n := range missing {
		t.Errorf("%s: stderr does not report Composer's deprecation notice %q", label, n)
	}

	messages, start := testutil.ErrorRendering(want)
	if len(messages) == 0 {
		if d := textDiff(want, got); d != "" {
			t.Errorf("%s: stderr differs (- Composer, + maestro):\n%s", label, d)
		}

		return
	}

	head, hints, links := composerHints(want[:start])
	if hints > 0 && strings.Count(got, "Hint: ") < hints {
		t.Errorf("%s: stderr does not report Composer's %d hint(s) about the error:\n%s", label, hints, got)
	}
	for _, link := range links {
		if !strings.Contains(got, link) {
			t.Errorf("%s: stderr does not give the link %s of Composer's hint about the error:\n%s", label, link, got)
		}
	}
	if !strings.HasPrefix(got, head) {
		gotHead := got
		if n := strings.Count(head, "\n"); n < strings.Count(got, "\n") {
			gotHead = got[:lineEnd(got, n)]
		}

		if d := textDiff(head, gotHead); d != "" {
			t.Errorf("%s: stderr before the error differs (- Composer, + maestro):\n%s", label, d)
		}
	}

	rest := testutil.CompactMessage(got[min(len(head), len(got)):])
	for _, m := range messages {
		if !strings.Contains(rest, m) {
			t.Errorf("%s: stderr does not report Composer's error %q:\n%s", label, m, got)
		}
	}
}

// composerHint matches a line of Application::hintCommonErrors (and
// HttpDownloader::getExceptionHints) that Composer writes before rendering
// an exception. maestro reports them with the error as hints ("Hint: "),
// in its own wording.
var composerHint = regexp.MustCompile(`^(?:The following exception |The disk hosting |Check https://getcomposer\.org/|Plugins have been disabled|If you intend to run Composer without connecting to the internet)`)

// hintLink is a link in a hint of Composer's.
var hintLink = regexp.MustCompile(`https://\S+`)

// composerHints removes the hint lines that end what Composer wrote
// before an error's rendering, returning the rest, how many hints there
// were (a "Check ... for details" line counts with the hint it follows)
// and the links they give.
func composerHints(head string) (rest string, hints int, links []string) {
	lines := strings.SplitAfter(head, "\n")
	end := len(lines)
	if end > 0 && lines[end-1] == "" {
		end--
	}
	n := end
	for n > 0 && composerHint.MatchString(lines[n-1]) {
		if !strings.HasPrefix(lines[n-1], "Check ") {
			hints++
		}
		links = append(links, hintLink.FindAllString(lines[n-1], -1)...)
		n--
	}

	return strings.Join(lines[:n], ""), hints, links
}

// lineEnd is the byte offset just after the n-th "\n" of s.
func lineEnd(s string, n int) int {
	off := 0

	for range n {
		off += strings.IndexByte(s[off:], '\n') + 1
	}

	return off
}

// progressLine matches a progress bar line: "n/N [===>---] p%" or, for a
// bar without a maximum (no job was active when Loop::wait started), its
// redraws on one line ("    0 [>---]    0 [->--]").
// At -v the bar shows the elapsed time, and redraws while still at step 0
// stay on one line.
var progressLine = regexp.MustCompile(`^(?:(?: *\d+/\d+ \[[=>-]*\] +\d+%(?: +(?:< )?\d+ [a-z]+)?)+|(?: +\d+ \[[=>-]*\](?: +(?:< )?\d+ [a-z]+)?)+)$`)

// timings are the durations Composer prints at -vv ("Pool optimizer
// completed in 0.003 seconds", "Dependency resolution completed in ...").
var timings = regexp.MustCompile(`(completed in )\d+(?:\.\d+)? seconds`)

// poolBuildTime is the duration "Built pool in 0.00046s" prints at -vvv, PHP's
// string form of a float, which may have an exponent.
var poolBuildTime = regexp.MustCompile(`(Built pool in )[0-9.eE+-]+s`)

// tmpFile is FileDownloader's temporary dist file, vendor/composer/tmp-<md5
// of the package and spl_object_hash($package)>: the object hash varies
// between processes. Its hex digits become "x", also where an exception
// box wrapped the name (at a PHP_EOL, "\r\n" on Windows), so the layout is
// kept. Messages may name it with Windows' backslashes.
var tmpFile = regexp.MustCompile(`[/\\]tmp-[0-9a-f]+(?: *\r?\n +[0-9a-f]+)?`)

// maestroVersion is the line `maestro --version` adds on stderr after
// Composer's (cmd/maestro's doc): maestro names its own build there.
var maestroVersion = regexp.MustCompile(`(?m)^Maestro version .*\n`)

// normalizeScript replaces the script a tool runs as (Composer's phar,
// maestro's binary as maestroScript) in its output: help texts show it
// ($_SERVER['PHP_SELF'] for %command.full_name%, also realpath()ed; in
// JSON with escaped slashes) and the completion script and its help name
// it by its basename. Its paths become "@SCRIPT@" and then its basename
// "@SCRIPT_NAME@".
func normalizeScript(s, script string) string {
	paths := []string{script}
	if real, err := filepath.EvalSymlinks(script); err == nil {
		paths = append(paths, real)
	}

	for _, p := range paths {
		escaped := strings.NewReplacer(`\`, `\\`, "/", `\/`).Replace(p)
		s = strings.NewReplacer(p, "@SCRIPT@", escaped, "@SCRIPT@").Replace(s)
	}

	return strings.ReplaceAll(s, filepath.Base(script), "@SCRIPT_NAME@")
}

// normalizeOutput applies the global normalisations (see the file comment).
func normalizeOutput(s string) string {
	lines := strings.Split(s, "\n")
	out := lines[:0]

	inBar := false

	for _, line := range lines {
		// On Windows a line ends in PHP_EOL, "\r\n": the "\r" stays (it is
		// compared) but is not part of a progress bar line.
		if progressLine.MatchString(strings.TrimSuffix(line, "\r")) {
			if !inBar {
				out = append(out, "<progress bar>")
			}

			inBar = true

			continue
		}

		inBar = false

		out = append(out, line)
	}

	s = strings.Join(out, "\n")
	s = timings.ReplaceAllString(s, "${1}<time> seconds")
	s = poolBuildTime.ReplaceAllString(s, "${1}<time>s")
	s = tmpFile.ReplaceAllStringFunc(s, func(m string) string {
		return m[:len("/tmp-")] + regexp.MustCompile(`[0-9a-f]`).ReplaceAllString(m[len("/tmp-"):], "x")
	})

	s = testutil.NormalizeBanner(s)
	s = withoutOwnCommands(s)
	s = console.WithComposerCompletionShells(s)

	return maestroVersion.ReplaceAllString(s, "")
}

var ownCommands = sync.OnceValue(commandtest.OwnCommands)

var ownCommandDescriptions = sync.OnceValue(func() []*regexp.Regexp {
	if len(ownCommands()) == 0 {
		return nil
	}
	quoted := make([]string, 0, len(ownCommands()))
	for _, name := range ownCommands() {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	name := "(?:" + strings.Join(quoted, "|") + ")"
	style := "(?:\x1b\\[[0-9;]*m)*"

	return []*regexp.Regexp{
		regexp.MustCompile(`(?s)\n *<command id="` + name + `" .*?\n    </command>`),
		regexp.MustCompile(`\n *<command>` + name + `</command>`),
		regexp.MustCompile(`\n\* \[` + "`" + name + "`" + `\]\(#` + name + `\)`),
		regexp.MustCompile("(?s)`" + name + "`\n-+\n.*?\n(`[^`\n]+`\n-+\n)"),
		regexp.MustCompile(`(?m)^ *` + style + name + style + ` +\S.*\n`),
		regexp.MustCompile(`\r?\n` + name + `(\r?\n)?\z`),
		regexp.MustCompile(`(?m)^` + name + `\r?\n`),
	}
})

func withoutOwnCommands(s string) string {
	if strings.HasPrefix(s, `{"application":`) {
		stripped, _, err := commandtest.WithoutCommandsJSON(s, ownCommands())
		if err != nil {
			return s
		}

		return stripped
	}

	for _, re := range ownCommandDescriptions() {
		s = re.ReplaceAllString(s, "${1}")
	}

	return s
}

// textDiff is a unified diff of two texts ("" when equal).
func textDiff(want, got string) string {
	if want == got {
		return ""
	}

	dir, err := os.MkdirTemp("", "e2e-diff")
	if err != nil {
		return err.Error()
	}
	defer os.RemoveAll(dir)

	a, b := filepath.Join(dir, "composer"), filepath.Join(dir, "maestro")
	_ = os.WriteFile(a, []byte(want), 0o644)
	_ = os.WriteFile(b, []byte(got), 0o644)

	out, err := exec.Command("diff", "-u", a, b).CombinedOutput()
	if _, notRun := err.(*exec.Error); notRun { //nolint:errorlint // exec returns it unwrapped
		// no diff (a Windows without Git's usr/bin on PATH): both texts,
		// quoted so that a "\r" shows
		return fmt.Sprintf("- %q\n+ %q", want, got)
	}

	lines := strings.Split(string(out), "\n")
	if len(lines) > 2 {
		lines = lines[2:] // the file names
	}

	const maxLines = 80
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], fmt.Sprintf("... %d more lines", len(lines)-maxLines))
	}

	return strings.Join(lines, "\n")
}

func formatTimes(tm timing) string {
	var parts []string

	for _, k := range []string{"composer cold", "maestro cold", "composer warm", "maestro warm"} {
		if d, ok := tm.times[k]; ok {
			parts = append(parts, fmt.Sprintf("%s %s", k, d.Round(10*time.Millisecond)))
		}
	}

	return strings.Join(parts, ", ")
}

// speedReport is the Markdown table of wall times (summed over a
// scenario's steps).
func speedReport(timings []timing, phases []string) string {
	var b strings.Builder

	b.WriteString("| Scenario |")

	for _, p := range phases {
		fmt.Fprintf(&b, " Composer %s | maestro %s | speed-up |", p, p)
	}

	b.WriteString("\n|---|")

	for range phases {
		b.WriteString("---:|---:|---:|")
	}

	b.WriteString("\n")

	sums := map[string]time.Duration{}

	row := func(name string, times map[string]time.Duration) {
		fmt.Fprintf(&b, "| %s |", name)

		for _, p := range phases {
			c, m := times["composer "+p], times["maestro "+p]
			speedup := "-"

			if m > 0 {
				speedup = fmt.Sprintf("%.1fx", float64(c)/float64(m))
			}

			fmt.Fprintf(&b, " %.2fs | %.2fs | %s |", c.Seconds(), m.Seconds(), speedup)
		}

		b.WriteString("\n")
	}

	for _, tm := range timings {
		row(tm.scenario, tm.times)

		for k, d := range tm.times {
			sums[k] += d
		}
	}

	row("**total**", sums)

	return b.String()
}

// emptyBinDirs drops an empty */vendor/bin from Composer's tree when
// maestro has none: deviation 7 in docs/PORTING.md. Composer's
// BinaryInstaller::removeBinaries creates the bin dir even for packages
// without binaries, so removals leave it behind empty depending on the order
// they finish (plugin-captainhook's `install --no-dev` left it in 4 of 80
// runs); maestro never creates it there.
func emptyBinDirs(composer, maestro map[string]entry) {
	for dir, e := range composer {
		if e.kind != "dir" || !strings.HasSuffix(dir, "/vendor/bin") && dir != "vendor/bin" {
			continue
		}

		if _, ok := maestro[dir]; ok {
			continue
		}

		empty := true
		for p := range composer {
			if strings.HasPrefix(p, dir+"/") {
				empty = false

				break
			}
		}

		if empty {
			delete(composer, dir)
		}
	}
}

func TestE2EEnv_DropsCallerCredentials(t *testing.T) {
	const token = "not-a-real-token"
	t.Setenv("COMPOSER_AUTH", `{"github-oauth":{"github.com":"`+token+`"}}`)

	for _, kv := range e2eEnv(t.TempDir()) {
		if name, value, _ := strings.Cut(kv, "="); strings.Contains(value, token) {
			t.Errorf("e2eEnv passes the caller's credentials on in %s", name)
		}
	}
}

func TestComposerHints(t *testing.T) {
	head := "Loading composer repositories\r\n" +
		"The following exception is caused by a process timeout\r\n" +
		"Check https://getcomposer.org/doc/06-config.md#process-timeout for details\r\n"

	rest, hints, links := composerHints(head)
	if rest != "Loading composer repositories\r\n" || hints != 1 || !slices.Equal(links, []string{"https://getcomposer.org/doc/06-config.md#process-timeout"}) {
		t.Errorf("composerHints: %q, %d, %q", rest, hints, links)
	}
}

func TestNormalizeScript(t *testing.T) {
	script := "/x/bin/" + maestroScript
	for _, c := range []struct{ in, want string }{
		{script + " completion bash", "@SCRIPT@ completion bash"},
		{`"<info>\/x\/bin\/e2e-maestro list<\/info>"`, `"<info>@SCRIPT@ list<\/info>"`},
		{"complete -F _sf_e2e-maestro e2e-maestro\n", "complete -F _sf_@SCRIPT_NAME@ @SCRIPT_NAME@\n"},
		{"tee /etc/bash_completion.d/e2e-maestro", "tee /etc/bash_completion.d/@SCRIPT_NAME@"},
		{"maestro/e2e maestro", "maestro/e2e maestro"},
	} {
		if got := normalizeScript(c.in, script); got != c.want {
			t.Errorf("normalizeScript(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWithoutOwnCommands(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{
			`{"application":{"name":"Composer","version":"2.11.3"},"commands":[{"name":"prohibits","usage":["prohibits"],"definition":{"arguments":{"package":{"name":"package"}},"options":{"help":{"name":"--help"}}},"hidden":false},{"name":"raise","description":"Raises","usage":["raise [-t|--target TARGET]"],"help":"The <info>raise<\/info> command","definition":{"arguments":{"packages":{"name":"packages"}},"options":{"target":{"name":"--target"}}},"hidden":false},{"name":"reinstall","usage":["reinstall"],"hidden":false}],"namespaces":[{"id":"_global","commands":["prohibits","raise","reinstall"]}]}`,
			`{"application":{"name":"Composer","version":"2.11.3"},"commands":[{"name":"prohibits","usage":["prohibits"],"definition":{"arguments":{"package":{"name":"package"}},"options":{"help":{"name":"--help"}}},"hidden":false},{"name":"reinstall","usage":["reinstall"],"hidden":false}],"namespaces":[{"id":"_global","commands":["prohibits","reinstall"]}]}`,
		},
		{
			"  \x1b[32mprohibits\x1b[39m  [why-not] Shows\n  \x1b[32mraise\x1b[39m      Raises\n  \x1b[32mreinstall\x1b[39m  Uninstalls\n",
			"  \x1b[32mprohibits\x1b[39m  [why-not] Shows\n  \x1b[32mreinstall\x1b[39m  Uninstalls\n",
		},
		{"  raise      Raises\n  reinstall  Uninstalls\n", "  reinstall  Uninstalls\n"},
		{"self-update\nraise\npest:dump-plugins", "self-update\npest:dump-plugins"},
		{"self-update\nselfupdate\nraise", "self-update\nselfupdate"},
		{"raise\r\nreinstall", "reinstall"},
		{"self-update\r\nraise\r\n", "self-update\r\n"},
		{"self-update\r\nraise", "self-update"},
		{"self-update\nraise\r\n", "self-update\r\n"},
		{"self-update\nraise\n", "self-update\n"},
		{"raise\r\n", ""},
		{"raised\npraise\nraise-it", "raised\npraise\nraise-it"},
	} {
		if got := withoutOwnCommands(c.in); got != c.want {
			t.Errorf("withoutOwnCommands(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
