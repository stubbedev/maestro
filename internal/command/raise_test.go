package command_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stubbedev/maestro/internal/command/commandtest"
	"github.com/stubbedev/maestro/internal/pkg"
)

// raiseRepository is a package repository of metapackages, so that
// updates install them without downloading anything.
func raiseRepository(versions map[string][]string, requires map[string]string) string {
	var entries []string
	for _, name := range slices.Sorted(maps.Keys(versions)) {
		for _, v := range versions[name] {
			entry := `{"name": "` + name + `", "version": "` + v + `", "type": "metapackage"`
			if r, ok := requires[name+"@"+v]; ok {
				entry += `, "require": ` + r
			}
			entries = append(entries, entry+"}")
		}
	}

	return `"repositories": [{"type": "package", "package": [` + strings.Join(entries, ", ") + `]}]`
}

// lockRaise writes a composer.lock locking each name => version, the
// names under dev in its packages-dev.
func lockRaise(t *testing.T, locked map[string]string, dev ...string) {
	t.Helper()
	var packages, devPackages []pkg.PackageInterface
	for _, name := range slices.Sorted(maps.Keys(locked)) {
		p := commandtest.GetPackage(t, name, locked[name])
		p.SetType("metapackage")
		if slices.Contains(dev, name) {
			devPackages = append(devPackages, p)
		} else {
			packages = append(packages, p)
		}
	}
	commandtest.CreateComposerLock(t, packages, devPackages)
}

func runRaise(t *testing.T, args ...any) commandtest.Streams {
	t.Helper()
	s := commandtest.GetApplicationTester(t).RunStreams(append([]any{"command", "raise"}, args...)...)
	if s.Err != nil {
		t.Fatalf("raise: %v\nstdout:\n%s\nstderr:\n%s", s.Err, s.Stdout, s.Stderr)
	}

	return s
}

func TestRaiseCommand_RewritesEachOperatorAndSkipsTheRest(t *testing.T) {
	repo := raiseRepository(map[string][]string{
		"a/caret":  {"1.2.0", "3.1.4"},
		"a/tilde":  {"1.2.0", "3.1.4"},
		"a/tilde3": {"1.2.3", "3.1.4"},
		"a/exact":  {"1.2.3", "3.1.4"},
		"a/flag":   {"1.0.0", "3.1.4"},
		"a/zero":   {"0.3.1", "0.5.2"},
		"a/same":   {"2.0.0"},
		"u/or":     {"1.0.0", "3.0.0"},
		"u/range":  {"1.0.0", "3.0.0"},
		"u/wild":   {"1.0.0", "3.0.0"},
		"u/star":   {"1.0.0", "3.0.0"},
	}, nil)
	composerJSON := `{` + repo + `,
		"require": {"php": ">=7", "a/caret": "^1.2", "a/tilde": "~1.2", "a/tilde3": "~1.2.3", "a/exact": "1.2.3", "a/flag": "^1.0@beta",
			"u/or": "^1.0 || ^3.0", "u/range": ">=1.0 <2.0", "u/wild": "1.0.*", "u/star": "*", "n/missing": "^1.0"},
		"require-dev": {"a/zero": "^0.3", "a/same": "^2.0"}}`
	commandtest.InitTempComposer(t, composerJSON, nil, nil, true)
	lockRaise(t, map[string]string{
		"a/caret": "1.2.0", "a/tilde": "1.2.0", "a/tilde3": "1.2.3", "a/exact": "1.2.3", "a/flag": "1.0.0",
		"u/or": "1.0.0", "u/range": "1.0.0", "u/wild": "1.0.0", "u/star": "1.0.0",
		"a/zero": "0.3.1", "a/same": "2.0.0",
	}, "a/zero", "a/same")
	jsonBefore, lockBefore := readFile(t, "composer.json"), readFile(t, "composer.lock")

	s := runRaise(t, "--dry-run", true, "--format", "json")

	want := `{
    "raises": [
        {
            "name": "a/caret",
            "section": "require",
            "from": "^1.2",
            "to": "^3.1",
            "version": "3.1.4",
            "level": "major"
        },
        {
            "name": "a/tilde",
            "section": "require",
            "from": "~1.2",
            "to": "~3.1",
            "version": "3.1.4",
            "level": "major"
        },
        {
            "name": "a/tilde3",
            "section": "require",
            "from": "~1.2.3",
            "to": "~3.1.4",
            "version": "3.1.4",
            "level": "major"
        },
        {
            "name": "a/exact",
            "section": "require",
            "from": "1.2.3",
            "to": "3.1.4",
            "version": "3.1.4",
            "level": "major"
        },
        {
            "name": "a/flag",
            "section": "require",
            "from": "^1.0@beta",
            "to": "^3.1@beta",
            "version": "3.1.4",
            "level": "major"
        },
        {
            "name": "a/zero",
            "section": "require-dev",
            "from": "^0.3",
            "to": "^0.5.2",
            "version": "0.5.2",
            "level": "minor"
        }
    ],
    "skipped": [
        {
            "name": "u/or",
            "section": "require",
            "constraint": "^1.0 || ^3.0",
            "reason": "unsupported-constraint"
        },
        {
            "name": "u/range",
            "section": "require",
            "constraint": ">=1.0 <2.0",
            "reason": "unsupported-constraint"
        },
        {
            "name": "u/wild",
            "section": "require",
            "constraint": "1.0.*",
            "reason": "unsupported-constraint"
        },
        {
            "name": "u/star",
            "section": "require",
            "constraint": "*",
            "reason": "unsupported-constraint"
        },
        {
            "name": "n/missing",
            "section": "require",
            "constraint": "^1.0",
            "reason": "not-installed"
        }
    ],
    "held-back": [],
    "kept": []
}
`
	if s.Code != 0 || s.Stdout != want {
		t.Errorf("exit %d, stdout:\n%s\nwant:\n%s\nstderr:\n%s", s.Code, s.Stdout, want, s.Stderr)
	}
	if readFile(t, "composer.json") != jsonBefore || readFile(t, "composer.lock") != lockBefore {
		t.Error("a dry run changed composer.json or composer.lock")
	}

	again := runRaise(t, "--dry-run", true, "--format", "json")
	if again.Stdout != s.Stdout {
		t.Errorf("a second dry run printed\n%s\nthe first\n%s", again.Stdout, s.Stdout)
	}
}

func TestRaiseCommand_TextDryRun(t *testing.T) {
	commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
		"a/a": {"1.2.0", "2.1.0"},
		"u/u": {"1.0.0"},
	}, nil)+`, "require": {"a/a": "^1.2", "u/u": "1.0.*"}}`, nil, nil, true)
	lockRaise(t, map[string]string{"a/a": "1.2.0", "u/u": "1.0.0"})

	s := runRaise(t, "--dry-run", true)

	if s.Code != 0 {
		t.Errorf("exit %d", s.Code)
	}
	if want := "./composer.json would be updated with:\na/a require ^1.2 => ^2.1 major\nRaises: 1 major raise, 0 minor raises, 0 patch raises\n"; commandtest.TrimLines(s.Stdout)+"\n" != want {
		t.Errorf("stdout:\n%q\nwant:\n%q", s.Stdout, want)
	}
	if want := "Looking up the latest releases of 1 package\nSkipped u/u (require): 1.0.* is not a caret, tilde or exact version constraint.\n"; s.Stderr != want {
		t.Errorf("stderr:\n%q\nwant:\n%q", s.Stderr, want)
	}
}

func TestRaiseCommand_Targets(t *testing.T) {
	tests := []struct {
		target string
		want   []string
	}{
		{"latest", []string{`"t/caret"`, `"to": "^3.1"`, `"t/tilde"`, `"to": "~3.1.4"`}},
		{"minor", []string{`"t/caret"`, `"to": "^1.4"`, `"t/tilde"`, `"to": "~1.4.1"`}},
		{"patch", []string{`"t/tilde"`, `"to": "~1.2.7"`, `"level": "patch"`}},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
				"t/caret": {"1.2.0", "1.2.7", "1.4.1", "3.1.4"},
				"t/tilde": {"1.2.0", "1.2.7", "1.4.1", "3.1.4"},
			}, nil)+`, "require": {"t/caret": "^1.2", "t/tilde": "~1.2.0"}}`, nil, nil, true)
			lockRaise(t, map[string]string{"t/caret": "1.2.0", "t/tilde": "1.2.0"})

			s := runRaise(t, "--dry-run", true, "--format", "json", "--target", tt.target)

			raises, _, _ := strings.Cut(s.Stdout, `"skipped"`)
			for _, w := range tt.want {
				if !strings.Contains(raises, w) {
					t.Errorf("raises lack %s:\n%s", w, raises)
				}
			}
			if tt.target == "patch" && strings.Contains(raises, `"t/caret"`) {
				t.Errorf("--target=patch raised ^1.2:\n%s", raises)
			}
		})
	}
}

func TestRaiseCommand_InvalidTarget(t *testing.T) {
	commandtest.InitTempComposer(t, `{"require": {}}`, nil, nil, true)

	s := commandtest.GetApplicationTester(t).RunStreams("command", "raise", "--target", "major")

	if s.Err == nil || !strings.Contains(s.Err.Error(), `Invalid --target value "major"`) {
		t.Errorf("err = %v", s.Err)
	}
}

func TestRaiseCommand_Filters(t *testing.T) {
	tests := []struct {
		name string
		args []any
		want []string
	}{
		{"all", nil, []string{"f/prod", "f/other", "f/dev"}},
		{"--dev-only", []any{"--dev-only", true}, []string{"f/dev"}},
		{"-D", []any{"-D", true}, []string{"f/dev"}},
		{"--no-dev-only", []any{"--no-dev-only", true}, []string{"f/prod", "f/other"}},
		{"-R", []any{"-R", true}, []string{"f/prod", "f/other"}},
		{"names", []any{"packages", []string{"f/prod", "F/DEV"}}, []string{"f/prod", "f/dev"}},
		{"pattern", []any{"packages", []string{"f/*o*"}}, []string{"f/prod", "f/other"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
				"f/prod":  {"1.0.0", "2.0.0"},
				"f/other": {"1.0.0", "2.0.0"},
				"f/dev":   {"1.0.0", "2.0.0"},
			}, nil)+`, "require": {"f/prod": "^1.0", "f/other": "^1.0"}, "require-dev": {"f/dev": "^1.0"}}`, nil, nil, true)
			lockRaise(t, map[string]string{"f/prod": "1.0.0", "f/other": "1.0.0", "f/dev": "1.0.0"}, "f/dev")

			s := runRaise(t, append([]any{"--dry-run", true}, tt.args...)...)

			var got []string
			for line := range strings.SplitSeq(commandtest.TrimLines(s.Stdout), "\n") {
				if name, _, ok := strings.Cut(line, " "); ok && strings.HasPrefix(name, "f/") {
					got = append(got, name)
				}
			}
			if strings.Join(got, " ") != strings.Join(tt.want, " ") {
				t.Errorf("raised %q, want %q\n%s", got, tt.want, s.Stdout)
			}
		})
	}
}

func TestRaiseCommand_KeepsWithinPlatform(t *testing.T) {
	commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
		"p/p": {"1.0.0", "1.1.0", "2.0.0"},
	}, map[string]string{"p/p@2.0.0": `{"php": ">=99"}`})+`, "config": {"platform": {"php": "8.1.0"}}, "require": {"p/p": "^1.0"}}`, nil, nil, true)
	lockRaise(t, map[string]string{"p/p": "1.0.0"})

	s := runRaise(t, "--dry-run", true, "--format", "json")
	if !strings.Contains(s.Stdout, `"to": "^1.1"`) || strings.Contains(s.Stdout, `"to": "^2.0"`) {
		t.Errorf("stdout:\n%s", s.Stdout)
	}

	s = runRaise(t, "--dry-run", true, "--format", "json", "--ignore-platform-req", "php")
	if !strings.Contains(s.Stdout, `"to": "^2.0"`) {
		t.Errorf("with --ignore-platform-req=php, stdout:\n%s", s.Stdout)
	}
}

// raiseConflictProject is a locked project where b/b 2.0.0 needs the a/a
// 1.x that raising a/a leaves behind.
func raiseConflictProject(t *testing.T) {
	t.Helper()
	commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
		"a/a": {"1.2.0", "2.1.4"},
		"b/b": {"1.0.0", "2.0.0"},
		"c/c": {"1.0.0", "1.1.5"},
	}, map[string]string{"b/b@2.0.0": `{"a/a": "^1"}`})+`, "require": {"a/a": "^1.2", "b/b": "~1.0", "c/c": "1.0.0"}}`, nil, nil, true)
	if s := commandtest.GetApplicationTester(t).RunStreams("command", "update", "--no-audit", true); s.Err != nil || s.Code != 0 {
		t.Fatalf("update: %d %v\n%s", s.Code, s.Err, s.Stderr)
	}
}

// A requirement no newer release of which resolves with the others is
// kept as it is, with why, and the others are raised.
func TestRaiseCommand_KeepsWhatNoNewerReleaseResolves(t *testing.T) {
	raiseConflictProject(t)

	s := runRaise(t)

	if s.Code != 0 {
		t.Fatalf("exit %d\n%s", s.Code, s.Stderr)
	}
	composerJSON := readFile(t, "composer.json")
	for _, want := range []string{`"a/a": "^2.1"`, `"b/b": "~1.0"`, `"c/c": "1.1.5"`} {
		if !strings.Contains(composerJSON, want) {
			t.Errorf("composer.json lacks %s:\n%s", want, composerJSON)
		}
	}
	assertLockFresh(t)
	lock := readFile(t, "composer.lock")
	if !strings.Contains(lock, `"version": "2.1.4"`) || !strings.Contains(lock, `"version": "1.1.5"`) {
		t.Errorf("composer.lock does not lock the raised versions:\n%s", lock)
	}
	if !strings.Contains(s.Stderr, "Kept b/b (require) at ~1.0: ~2.0 does not resolve, nor does any smaller raise.") {
		t.Errorf("stderr does not name the requirement kept:\n%s", s.Stderr)
	}
	progress := "Looking up the latest releases of 3 packages\n" +
		"Resolving 3 raised requirements\n" +
		"  - Setting aside 2 raised requirements involved in conflicts, resolving the other 1\n" +
		"Retrying 2 raised requirements set aside\n" +
		"  - a/a ^2.1\n" +
		"  - b/b ~2.0\n" +
		"Looking for the latest releases that resolve of 1 requirement\n"
	if !strings.HasPrefix(s.Stderr, progress) {
		t.Errorf("stderr does not report the progress:\n%s\nwant prefix:\n%s", s.Stderr, progress)
	}
}

func TestRaiseCommand_ReportsTheRequirementsKept(t *testing.T) {
	raiseConflictProject(t)

	s := runRaise(t, "--format", "json")

	if s.Code != 0 {
		t.Fatalf("exit %d\n%s", s.Code, s.Stderr)
	}
	keptPart := s.Stdout[strings.Index(s.Stdout, `"kept"`):]
	if !strings.Contains(keptPart, `"name": "b/b"`) || !strings.Contains(keptPart, "b/b 2.0.0 requires a/a ^1") || strings.Contains(keptPart, `"name": "a/a"`) {
		t.Errorf("kept:\n%s", keptPart)
	}
}

// Raises that only resolve together, a library's new major and a package
// whose new major needs it, are raised together; a requirement whose
// raise conflicts with them is kept.
func TestRaiseCommand_RaisesWhatOnlyResolvesTogether(t *testing.T) {
	commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
		"a/a": {"1.0.0", "2.0.0"},
		"b/b": {"1.0.0", "2.0.0"},
		"c/c": {"1.0.0", "2.0.0"},
	}, map[string]string{
		"b/b@1.0.0": `{"a/a": "^1"}`,
		"b/b@2.0.0": `{"a/a": "^2"}`,
		"c/c@2.0.0": `{"a/a": "^1"}`,
	})+`, "require": {"a/a": "^1.0", "b/b": "^1.0", "c/c": "^1.0"}}`, nil, nil, true)
	if s := commandtest.GetApplicationTester(t).RunStreams("command", "update", "--no-audit", true); s.Err != nil || s.Code != 0 {
		t.Fatalf("update: %d %v\n%s", s.Code, s.Err, s.Stderr)
	}

	s := runRaise(t)

	if s.Code != 0 {
		t.Fatalf("exit %d\n%s", s.Code, s.Stderr)
	}
	composerJSON := readFile(t, "composer.json")
	for _, want := range []string{`"a/a": "^2.0"`, `"b/b": "^2.0"`, `"c/c": "^1.0"`} {
		if !strings.Contains(composerJSON, want) {
			t.Errorf("composer.json lacks %s:\n%s", want, composerJSON)
		}
	}
	assertLockFresh(t)
	for _, want := range []string{"  - a/a ^2.0 together with b/b\n", "Kept c/c (require) at ^1.0: ^2.0 does not resolve, nor does any smaller raise."} {
		if !strings.Contains(s.Stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, s.Stderr)
		}
	}
}

// heldBackProject requires a/a ^1.0, whose 2.0.0 and 1.6.0 conflict with
// the c/c it also requires: 1.5.0 is the latest release that resolves.
func heldBackProject(t *testing.T) {
	t.Helper()
	commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
		"a/a": {"1.0.0", "1.5.0", "1.6.0", "2.0.0"},
		"c/c": {"1.0.0"},
	}, map[string]string{"c/c@1.0.0": `{"a/a": "<1.6"}`})+`, "require": {"a/a": "^1.0", "c/c": "^1.0"}}`, nil, nil, true)
	if s := commandtest.GetApplicationTester(t).RunStreams("command", "update", "--no-audit", true, "--prefer-lowest", true); s.Err != nil || s.Code != 0 {
		t.Fatalf("update: %d %v\n%s", s.Code, s.Err, s.Stderr)
	}
}

// A requirement whose latest release does not resolve is raised to the
// latest release that does.
func TestRaiseCommand_HoldsBackToTheLatestReleaseThatResolves(t *testing.T) {
	heldBackProject(t)

	s := runRaise(t)

	if s.Code != 0 {
		t.Fatalf("exit %d\n%s", s.Code, s.Stderr)
	}
	if composerJSON := readFile(t, "composer.json"); !strings.Contains(composerJSON, `"a/a": "^1.5"`) {
		t.Errorf("a/a was not raised to ^1.5:\n%s", composerJSON)
	}
	assertLockFresh(t)
	if lock := readFile(t, "composer.lock"); !strings.Contains(lock, `"version": "1.5.0"`) {
		t.Errorf("composer.lock does not lock a/a 1.5.0:\n%s", lock)
	}
	for _, want := range []string{
		"Looking for the latest releases that resolve of 1 requirement\n  - a/a ^1.5\n  - a/a ^1.6\n",
		"Held back a/a (require): ^1.0 => ^2.0 does not resolve, raising to ^1.5, the latest release that does.",
	} {
		if !strings.Contains(s.Stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, s.Stderr)
		}
	}
}

func TestRaiseCommand_ReportsTheRaisesHeldBack(t *testing.T) {
	heldBackProject(t)

	s := runRaise(t, "--format", "json")

	if s.Code != 0 {
		t.Fatalf("exit %d\n%s", s.Code, s.Stderr)
	}
	for _, want := range []string{
		`"name": "a/a",
            "section": "require",
            "from": "^1.0",
            "to": "^1.5",`,
		`"held-back": [
        {
            "name": "a/a",
            "section": "require",
            "from": "^1.0",
            "to": "^2.0",`,
		`"kept": []`,
	} {
		if !strings.Contains(s.Stdout, want) {
			t.Errorf("stdout lacks %s:\n%s", want, s.Stdout)
		}
	}
}

func TestRaiseCommand_InstallsTheRaises(t *testing.T) {
	commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
		"a/a": {"1.2.0", "2.1.4"},
	}, nil)+`, "require": {"a/a": "^1.2"}}`, nil, nil, true)
	if s := commandtest.GetApplicationTester(t).RunStreams("command", "update", "--no-audit", true); s.Err != nil || s.Code != 0 {
		t.Fatalf("update: %d %v\n%s", s.Code, s.Err, s.Stderr)
	}

	s := runRaise(t)

	if s.Code != 0 {
		t.Fatalf("exit %d\n%s", s.Code, s.Stderr)
	}
	assertLockFresh(t)
	if !strings.Contains(readFile(t, "composer.json"), `"a/a": "^2.1"`) || !strings.Contains(readFile(t, "vendor/composer/installed.json"), `"version": "2.1.4"`) {
		t.Errorf("a/a was not raised and installed:\n%s", s.Stderr)
	}
}

func TestRaiseCommand_TargetsWhatThePolicyAllows(t *testing.T) {
	commandtest.InitTempComposer(t, `{
		"repositories": {"packages": {
			"type": "package",
			"package": [
				{"name": "a/a", "version": "1.0.0", "type": "metapackage"},
				{"name": "a/a", "version": "2.0.0", "type": "metapackage"},
				{"name": "a/a", "version": "2.1.0", "type": "metapackage"},
				{"name": "a/a", "version": "3.0.0", "type": "metapackage"}
			],
			"security-advisories": {"a/a": [{
				"advisoryId": "PKSA-test-001",
				"packageName": "a/a",
				"remoteId": "CVE-2024-1234",
				"title": "Test Security Vulnerability",
				"link": "https://example.com/advisory",
				"cve": "CVE-2024-1234",
				"affectedVersions": ">=2.1.0,<3.0.0",
				"source": "test",
				"reportedAt": "2024-01-01 00:00:00",
				"composerRepository": "Package Repository",
				"severity": "high",
				"sources": [{"name": "test", "remoteId": "CVE-2024-1234"}]
			}]},
			"filter": {"malware": [{"package": "a/a", "constraint": ">=3.0.0", "reason": "malware"}]}
		}},
		"require": {"a/a": "^1.0"}
	}`, nil, nil, true)
	lockRaise(t, map[string]string{"a/a": "1.0.0"})

	s := runRaise(t, "--dry-run", true, "--format", "json")

	if !strings.Contains(s.Stdout, `"to": "^2.0"`) || !strings.Contains(s.Stdout, `"version": "2.0.0"`) {
		t.Errorf("raise does not target 2.0.0, the newest release neither an advisory nor a filter list blocks:\n%s", s.Stdout)
	}
}

func TestRaiseCommand_KeepsTheConstraintsPrecision(t *testing.T) {
	commandtest.InitTempComposer(t, `{`+raiseRepository(map[string][]string{
		"a/patch": {"2.5.108", "2.5.120"},
		"a/same":  {"0.21.0"},
		"a/major": {"4.0.0"},
	}, nil)+`, "require": {"a/patch": "^2.5.108", "a/same": "^0.21", "a/major": "^4"}}`, nil, nil, true)
	lockRaise(t, map[string]string{"a/patch": "2.5.108", "a/same": "0.21.0", "a/major": "4.0.0"})

	s := runRaise(t, "--dry-run", true, "--format", "json")

	if !strings.Contains(s.Stdout, `"from": "^2.5.108",
            "to": "^2.5.120"`) {
		t.Errorf("^2.5.108 is not raised to ^2.5.120:\n%s", s.Stdout)
	}
	for _, unchanged := range []string{"a/same", "a/major"} {
		if strings.Contains(s.Stdout, unchanged) {
			t.Errorf("%s is raised to the same lower bound:\n%s", unchanged, s.Stdout)
		}
	}
}
