package command_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stubbedev/maestro/internal/command/commandtest"
	"github.com/stubbedev/maestro/internal/composer"
	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/ui"
)

// helpGolden runs args and compares the display with testdata/<golden>,
// the reference Composer's output (tools/oracle/command/help.sh).
func helpGolden(t *testing.T, golden string, args ...any) {
	t.Helper()
	got, want := runHelp(t, golden, args...)
	compareHelp(t, golden, got, want)
}

// runHelp runs args in an empty project, as help.sh runs Composer, and
// returns the display and the golden.
func runHelp(t *testing.T, golden string, args ...any) (got, want string) {
	t.Helper()
	data, err := os.ReadFile("testdata/" + golden)
	if err != nil {
		t.Fatalf("%v (write Composer's with tools/oracle/command/help.sh, maestro's own commands' from maestro)", err)
	}
	commandtest.RunAs(t, "composer")
	commandtest.InitTempDir(t)

	appTester := commandtest.GetApplicationTester(t)
	if code, err := appTester.RunArgs(commandtest.Options{ComposerStyles: true}, args...); err != nil || code != 0 {
		t.Fatalf("run: %d %v", code, err)
	}

	return appTester.Display(true), string(data)
}

func compareHelp(t *testing.T, golden, got, want string) {
	t.Helper()
	if got != want {
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		t.Errorf("%s differs at byte %d:\n got %q\nwant %q", golden, i, tail(got, i), tail(want, i))
	}
}

// isOwnCommand is whether c is maestro's own (docs/PORTING.md deviation
// 10): Composer's goldens do not describe it.
func isOwnCommand(c console.Commander) bool {
	return strings.HasPrefix(c.PHPClass(), `Maestro\Command\`)
}

// listedCommands are the names `list` shows: every command but the
// hidden ones, without aliases.
func listedCommands(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, nc := range commandtest.NewApplication().All("") {
		cmd := nc.Command.Base()
		if nc.Name == cmd.Name() && !cmd.IsHidden() {
			names = append(names, nc.Name)
		}
	}
	slices.Sort(names)

	return names
}

// ownCommands are the names of maestro's own commands.
func ownCommands(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, nc := range commandtest.NewApplication().All("") {
		if nc.Name == nc.Command.Base().Name() && isOwnCommand(nc.Command) {
			names = append(names, nc.Name)
		}
	}
	slices.Sort(names)

	return names
}

// TestHelp_All compares `help <command>` of every listed command with
// Composer's (testdata/help/<command>.txt), or for maestro's own commands
// with maestro's: help texts are frozen.
func TestHelp_All(t *testing.T) {
	for _, name := range listedCommands(t) {
		t.Run(name, func(t *testing.T) { helpGolden(t, "help/"+name+".txt", "command", "help", "command_name", name) })
	}
}

// TestHelp_Quiet: `help -q` succeeds and writes nothing.
func TestHelp_Quiet(t *testing.T) {
	commandtest.InitTempDir(t)
	got := commandtest.GetApplicationTester(t).RunStreams("command", "help", "command_name", "install", "--quiet", true)
	if got != (commandtest.Streams{}) {
		t.Errorf("help -q: %+v, want exit 0 and no output", got)
	}
}

// TestHelp_List compares `list` with Composer's, all but the banner (the
// logo and version up to the first empty line, docs/PORTING.md deviation
// 8) and the lines of maestro's own commands (deviation 10), which it
// lists among Composer's.
func TestHelp_List(t *testing.T) {
	got, want := runHelp(t, "list.txt", "command", "list")
	gotBanner, gotRest, _ := strings.Cut(got, "\n\n")
	_, wantRest, _ := strings.Cut(want, "\n\n")
	own := ownCommands(t)
	lines := strings.SplitAfter(gotRest, "\n")
	composerLines := slices.DeleteFunc(slices.Clone(lines), func(line string) bool {
		name, _, _ := strings.Cut(strings.TrimSpace(line), " ")

		return strings.HasPrefix(line, "  ") && slices.Contains(own, name)
	})
	compareHelp(t, "list.txt", strings.Join(composerLines, ""), wantRest)
	if listed := len(lines) - len(composerLines); listed != len(own) {
		t.Errorf("list shows %d of maestro's own commands %v:\n%s", listed, own, gotRest)
	}

	// commandtest's runtime is maestro version "test".
	if wantBanner := ui.LogoText() + "\nMaestro version test (Composer " + composer.GetVersion() + " compatible)"; gotBanner != wantBanner {
		t.Errorf("banner:\n%s\nwant:\n%s", gotBanner, wantBanner)
	}
}

// TestHelp_ListJSON compares `list --format=json` (every command's
// definition) with Composer's, maestro's own commands left out of it.
func TestHelp_ListJSON(t *testing.T) {
	got, want := runHelp(t, "list.json", "command", "list", "--format", "json")
	decoded, err := php.JSONDecode(got, true)
	if err != nil {
		t.Fatalf("list --format=json: %v\n%s", err, got)
	}
	data := decoded.(*php.Array)
	own := ownCommands(t)
	field := func(a *php.Array, key string) any {
		v, ok := a.Get(key)
		if !ok {
			t.Fatalf("list --format=json has no %q in:\n%s", key, got)
		}

		return v
	}
	commands := field(data, "commands").(*php.Array)
	composerCommands := php.NewArray()
	for _, c := range commands.All() {
		if !slices.Contains(own, php.ToString(field(c.(*php.Array), "name"))) {
			composerCommands.Append(c)
		}
	}
	if listed := commands.Len() - composerCommands.Len(); listed != len(own) {
		t.Errorf("list --format=json describes %d of maestro's own commands %v", listed, own)
	}
	data.Set("commands", composerCommands)
	for _, ns := range field(data, "namespaces").(*php.Array).All() {
		namespace := ns.(*php.Array)
		names := php.NewArray()
		for _, name := range field(namespace, "commands").(*php.Array).All() {
			if !slices.Contains(own, php.ToString(name)) {
				names.Append(name)
			}
		}
		namespace.Set("commands", names)
	}
	stripped, err := php.JSONEncode(data, 0)
	if err != nil {
		t.Fatal(err)
	}
	compareHelp(t, "list.json", stripped, want)
}

func tail(s string, i int) string {
	return s[max(0, i-80):min(len(s), i+200)]
}
