package command_test

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stubbedev/maestro/internal/command/commandtest"
	"github.com/stubbedev/maestro/internal/console"
)

// completionCase is a run of `completion`: $SHELL, the arguments, and
// the result.
type completionCase struct {
	name  string
	shell string
	args  []any
	want  commandtest.Streams
}

// runCompletion runs each case as Composer's binary named "composer", as
// testdata/completion.bash was recorded (tools/oracle/command/help.sh),
// maestro's completion shells written as Composer's (docs/PORTING.md
// deviation 11).
func runCompletion(t *testing.T, cases []completionCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("SHELL", c.shell)
			commandtest.RunAs(t, "composer")
			commandtest.InitTempDir(t)
			got := commandtest.GetApplicationTester(t).RunStreams(append([]any{"command", "completion"}, c.args...)...)
			got.Stderr = console.WithComposerCompletionShells(got.Stderr)
			if got != c.want {
				t.Errorf("got %+v\nwant %+v", got, c.want)
			}
		})
	}
}

// TestCompletion_Dump: the script is Composer's byte for byte, for the
// shell given or guessed from $SHELL.
func TestCompletion_Dump(t *testing.T) {
	script, err := os.ReadFile("testdata/completion.bash")
	if err != nil {
		t.Fatal(err)
	}
	want := commandtest.Streams{Stdout: string(script)}
	runCompletion(t, []completionCase{
		{"given", "", []any{"shell", "bash"}, want},
		{"guessed from SHELL", "/usr/bin/bash", nil, want},
	})
}

// TestCompletion_DumpUnsupportedShell: an unsupported or undetected
// shell is reported on stderr alone, with exit code 2.
func TestCompletion_DumpUnsupportedShell(t *testing.T) {
	fish := commandtest.Streams{Code: 2, Stderr: `Detected shell "fish", which is not supported by Symfony shell completion (supported shells: "bash").` + "\n"}
	runCompletion(t, []completionCase{
		{"given", "/usr/bin/bash", []any{"shell", "fish"}, fish},
		{"guessed from SHELL", "/bin/fish", nil, fish},
		{"no SHELL", "", nil, commandtest.Streams{Code: 2, Stderr: `Shell not detected, Symfony shell completion only supports "bash").` + "\n"}},
	})
}

// TestCompletion_DumpZsh: maestro's zsh script (docs/PORTING.md deviation
// 11), for the shell given or guessed from $SHELL, defines the completion
// of the script's name and asks _complete for zsh's suggestions.
func TestCompletion_DumpZsh(t *testing.T) {
	for _, c := range []struct {
		name, shell string
		args        []any
	}{
		{"given", "/usr/bin/bash", []any{"shell", "zsh"}},
		{"guessed from SHELL", "/usr/bin/zsh", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("SHELL", c.shell)
			commandtest.RunAs(t, "composer")
			commandtest.InitTempDir(t)
			got := commandtest.GetApplicationTester(t).RunStreams(append([]any{"command", "completion"}, c.args...)...)
			if got.Code != 0 || got.Stderr != "" {
				t.Fatalf("completion zsh: %+v", got)
			}
			for _, want := range []string{"#compdef composer\n", "compdef _sf_composer composer\n", " _complete --no-interaction -szsh "} {
				if !strings.Contains(got.Stdout, want) {
					t.Errorf("script lacks %q:\n%s", want, got.Stdout)
				}
			}
		})
	}
}

// completeZsh runs `_complete --shell=zsh` on the tokens, the cursor on
// the last one, and returns its suggestions.
func completeZsh(t *testing.T, tokens ...string) []string {
	t.Helper()
	got := commandtest.GetApplicationTester(t).RunStreams("command", "_complete", "--shell", "zsh", "--current", strconv.Itoa(len(tokens)-1), "--input", tokens)
	if got.Code != 0 || got.Err != nil {
		t.Fatalf("_complete %q: %+v", tokens, got)
	}

	return strings.Split(strings.TrimRight(got.Stdout, "\n"), "\n")
}

// TestCompletion_ZshRaise: in zsh, raise completes like update: its name,
// its options with their descriptions, --target's values and the root
// requirements.
func TestCompletion_ZshRaise(t *testing.T) {
	commandtest.InitTempComposer(t, `{"require": {"a/a": "^1.0"}, "require-dev": {"d/d": "^1.0"}}`, nil, nil, false)
	for _, c := range []struct {
		tokens []string
		want   []string
	}{
		{[]string{"composer", "rai"}, []string{"raise"}},
		{[]string{"composer", "raise", "--ta"}, []string{"--target\tHow far to raise: \"latest\" (default), \"minor\" (stay within the current major version) or \"patch\" (stay within the current minor version).", "--dry-run\tOutputs the raises, but will not change anything."}},
		{[]string{"composer", "raise", "--target", ""}, []string{"latest", "minor", "patch"}},
		{[]string{"composer", "raise", ""}, []string{"a/a", "d/d"}},
	} {
		got := completeZsh(t, c.tokens...)
		for _, want := range c.want {
			if !slices.Contains(got, want) {
				t.Errorf("_complete %q: %q lacks %q", c.tokens, got, want)
			}
		}
	}
}
