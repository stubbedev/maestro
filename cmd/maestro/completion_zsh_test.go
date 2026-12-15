package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const zshCompletionProbe = `
fpath=("$1" $fpath)
_describe() { print -rl -- "${(@P)2}" }
compdef() { print -r -- "compdef $*" }
autoload -Uz _composer
words=("${@[2,-1]}")
CURRENT=$#words
_composer
`

const composerWithoutZshCompletion = `#!/bin/sh
for arg in "$@"; do
	if [ "$arg" = "-szsh" ]; then
		echo 'Shell completion is not supported for your shell: "zsh" (supported: "bash").' >&2
		exit 2
	fi
done
exec "$MAESTRO_BIN" "$@"
`

// zshCompletionEnv is a zsh with maestro's completion script installed as
// _composer on its $fpath, and a project to complete in.
type zshCompletionEnv struct {
	zsh, maestro, maestroAsComposer, fpath, project string
}

func newZshCompletionEnv(t *testing.T) zshCompletionEnv {
	t.Helper()

	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not found")
	}

	env := zshCompletionEnv{
		zsh:               zsh,
		maestro:           filepath.Join(t.TempDir(), "maestro"+exeSuffix),
		maestroAsComposer: t.TempDir(),
		fpath:             t.TempDir(),
		project:           t.TempDir(),
	}
	if out, err := exec.Command("go", "build", "-o", env.maestro, ".").CombinedOutput(); err != nil {
		t.Fatalf("building maestro: %v\n%s", err, out)
	}
	if err := os.Symlink(env.maestro, filepath.Join(env.maestroAsComposer, "composer")); err != nil {
		t.Fatal(err)
	}
	script, err := env.zshCommand(env.maestroAsComposer, "composer completion zsh").Output()
	if err != nil {
		t.Fatalf("composer completion zsh: %v", err)
	}
	if err := os.WriteFile(filepath.Join(env.fpath, "_composer"), script, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.project, "composer.json"), []byte(`{"require": {"a/a": "^1.0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	return env
}

// zshCommand runs script in a zsh without startup files, in the project,
// with binDir first on its PATH.
func (env zshCompletionEnv) zshCommand(binDir, script string, args ...string) *exec.Cmd {
	cmd := exec.Command(env.zsh, append([]string{"-f", "-c", script, "zsh"}, args...)...)
	home := filepath.Join(env.project, "home")
	cmd.Dir = env.project
	cmd.Env = append(os.Environ(),
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+home,
		"COMPOSER_HOME="+home,
		"MAESTRO_BIN="+env.maestro,
	)

	return cmd
}

// complete calls the autoloaded _composer, in a fresh zsh, on the tokens
// with the cursor on the last one, and returns what it hands _describe.
func (env zshCompletionEnv) complete(t *testing.T, binDir string, tokens ...string) []string {
	t.Helper()

	out, err := env.zshCommand(binDir, zshCompletionProbe, append([]string{env.fpath}, tokens...)...).Output()
	if err != nil {
		t.Fatalf("completing %q: %v", tokens, err)
	}

	return strings.Split(strings.TrimRight(string(out), "\n"), "\n")
}

func hasLineWithPrefix(lines []string, prefix string) bool {
	return slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, prefix) })
}

// TestZshCompletion_AutoloadedFirstCall: the script installed as _composer
// on $fpath completes on its very first call, not only once it has
// registered its function with compdef.
func TestZshCompletion_AutoloadedFirstCall(t *testing.T) {
	env := newZshCompletionEnv(t)

	got := env.complete(t, env.maestroAsComposer, "composer", "raise", "--ta")
	if !hasLineWithPrefix(got, "--target:") || !hasLineWithPrefix(got, "--dry-run:") {
		t.Errorf("first completion of raise's options: %q", got)
	}
	if hasLineWithPrefix(got, "compdef ") {
		t.Errorf("the autoloaded completer registered itself instead of completing: %q", got)
	}

	got = env.complete(t, env.maestroAsComposer, "composer", "raise", "--target", "")
	for _, want := range []string{"latest", "minor", "patch"} {
		if !slices.Contains(got, want) {
			t.Errorf("--target's values %q lack %q", got, want)
		}
	}
}

// TestZshCompletion_Eval: evaluated in .zshrc, the script registers its
// completer and completes nothing yet.
func TestZshCompletion_Eval(t *testing.T) {
	env := newZshCompletionEnv(t)

	out, err := env.zshCommand(env.maestroAsComposer, `compdef() { print -r -- "compdef $*" }; eval "$(composer completion zsh)"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "compdef _sf_composer composer" {
		t.Errorf("got %q", got)
	}
}

// TestZshCompletion_ComposerWithoutZsh: in a project whose composer is
// Composer itself, which completes bash only, the script falls back to
// the bash answers instead of completing nothing.
func TestZshCompletion_ComposerWithoutZsh(t *testing.T) {
	env := newZshCompletionEnv(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "composer"), []byte(composerWithoutZshCompletion), 0o755); err != nil {
		t.Fatal(err)
	}

	if got := env.complete(t, bin, "composer", "upd"); !slices.Contains(got, "update") {
		t.Errorf("command names: %q", got)
	}
	if got := env.complete(t, bin, "composer", "update", "--no-scr"); !slices.Contains(got, "--no-scripts") {
		t.Errorf("update's options: %q", got)
	}
}
