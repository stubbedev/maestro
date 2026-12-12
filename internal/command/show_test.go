// Ports tests/Composer/Test/Command/ShowCommandTest.php.

package command_test

import (
	gojson "encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/maestro/internal/command"
	"github.com/stubbedev/maestro/internal/command/commandtest"
	"github.com/stubbedev/maestro/internal/json"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/platform"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/semver"
)

func TestShowCommand_Show(t *testing.T) {
	cases := []struct {
		name     string
		command  gbKV
		expected string
		requires []string
	}{
		{"default shows installed with version and description", nil, `outdated/major 1.0.0
outdated/minor 1.0.0
outdated/patch 1.0.0
vendor/package 1.0.0 description of installed package`, nil},
		{"with -s and --installed shows list of installed + self package", gbParams("--installed", true, "--self", true), `outdated/major 1.0.0
outdated/minor 1.0.0
outdated/patch 1.0.0
root/pkg       1.2.3
vendor/package 1.0.0 description of installed package`, nil},
		{"with -s and --locked shows list of installed + self package", gbParams("--locked", true, "--self", true), `root/pkg      1.2.3
vendor/locked 3.0.0 description of locked package`, nil},
		{"with -a show available packages with description but no version", gbParams("-a", true), `outdated/major outdated/major v2.0.0 description
outdated/minor outdated/minor v1.1.1 description
outdated/patch outdated/patch v1.0.1 description
vendor/package generic description`, nil},
		{"show with --direct shows nothing if no deps", gbParams("--direct", true), ``, nil},
		{"show with --direct shows only root deps", gbParams("--direct", true), `outdated/major 1.0.0`, []string{"outdated/major", "*"}},
		{"outdated deps", gbParams("command", "outdated"), `Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
Everything up to date

Transitive dependencies not required in composer.json:
outdated/major 1.0.0 ~ 2.0.0
outdated/minor 1.0.0 <highlight>! 1.1.1</highlight>
outdated/patch 1.0.0 <highlight>! 1.0.1</highlight>`, nil},
		{"outdated deps sorting by age", gbParams("command", "outdated", "--sort-by-age", true), `Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
Everything up to date

Transitive dependencies not required in composer.json:
outdated/minor 1.0.0 <highlight>! 1.1.1</highlight> 2 years old
outdated/patch 1.0.0 <highlight>! 1.0.1</highlight> 2 weeks old
outdated/major 1.0.0 ~ 2.0.0 from today`, nil},
		{"outdated deps with --direct only show direct deps with updated", gbParams("command", "outdated", "--direct", true), `Legend:
! patch or minor release available - update recommended
~ major release available - update possible
outdated/major 1.0.0 ~ 2.0.0`, []string{"vendor/package", "*", "outdated/major", "*"}},
		{"outdated deps with --direct show msg if all up to date", gbParams("command", "outdated", "--direct", true), `All your direct dependencies are up to date`, []string{"vendor/package", "*"}},
		{"outdated deps with --major-only only shows major updates", gbParams("command", "outdated", "--major-only", true), `Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
Everything up to date

Transitive dependencies not required in composer.json:
outdated/major 1.0.0 ~ 2.0.0`, nil},
		{"outdated deps with --minor-only only shows minor updates", gbParams("command", "outdated", "--minor-only", true), `Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
outdated/minor 1.0.0 <highlight>! 1.1.1</highlight>

Transitive dependencies not required in composer.json:
outdated/major 1.0.0 <highlight>! 1.1.1</highlight>
outdated/patch 1.0.0 <highlight>! 1.0.1</highlight>`, []string{"outdated/minor", "*"}},
		{"outdated deps with --patch-only only shows patch updates", gbParams("command", "outdated", "--patch-only", true), `Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
Everything up to date

Transitive dependencies not required in composer.json:
outdated/major 1.0.0 <highlight>! 1.0.1</highlight>
outdated/minor 1.0.0 <highlight>! 1.0.1</highlight>
outdated/patch 1.0.0 <highlight>! 1.0.1</highlight>`, nil},
	}

	// The release ages are computed in PHP's default time zone, as
	// Composer's are (its test creates the dates with new
	// DateTimeImmutable() in that zone).
	var snap *platform.Snapshot
	if view, _, err := commandtest.Runtime().ComposerView(); err == nil {
		snap = view
	}

	loc := command.PHPDefaultTimezone(snap)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A run that straddles midnight in that zone sees "today" turn
			// into "this week"; it is repeated once.
			for attempt := 0; ; attempt++ {
				now := time.Now().In(loc)
				got := runShowCase(t, tc.requires, tc.command, now)

				if attempt == 0 && now.Format("20060102") != time.Now().In(loc).Format("20060102") {
					continue
				}

				gbAssertSame(t, php.Trim(tc.expected), got)

				break
			}
		})
	}
}

// runShowCase is one TestShowCommand_Show case at the moment now: the
// project, then `show` with the case's options.
func runShowCase(t *testing.T, requires []string, cmd gbKV, now time.Time) string {
	t.Helper()

	commandtest.InitTempComposer(t, php.ArrayOf(
		"name", "root/pkg",
		"version", "1.2.3",
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "v1.0.0"),

			gbRepoPackage("name", "outdated/major", "description", "outdated/major v1.0.0 description", "version", "v1.0.0"),
			gbRepoPackage("name", "outdated/major", "description", "outdated/major v1.0.1 description", "version", "v1.0.1"),
			gbRepoPackage("name", "outdated/major", "description", "outdated/major v1.1.0 description", "version", "v1.1.0"),
			gbRepoPackage("name", "outdated/major", "description", "outdated/major v1.1.1 description", "version", "v1.1.1"),
			gbRepoPackage("name", "outdated/major", "description", "outdated/major v2.0.0 description", "version", "v2.0.0"),

			gbRepoPackage("name", "outdated/minor", "description", "outdated/minor v1.0.0 description", "version", "1.0.0"),
			gbRepoPackage("name", "outdated/minor", "description", "outdated/minor v1.0.1 description", "version", "1.0.1"),
			gbRepoPackage("name", "outdated/minor", "description", "outdated/minor v1.1.0 description", "version", "1.1.0"),
			gbRepoPackage("name", "outdated/minor", "description", "outdated/minor v1.1.1 description", "version", "1.1.1"),

			gbRepoPackage("name", "outdated/patch", "description", "outdated/patch v1.0.0 description", "version", "1.0.0"),
			gbRepoPackage("name", "outdated/patch", "description", "outdated/patch v1.0.1 description", "version", "1.0.1"),
		),
		"require", gbRequireMap(requires...),
	), nil, nil, true)

	p := commandtest.GetPackage(t, "vendor/package", "v1.0.0")
	p.SetDescription(pkg.Str("description of installed package"))
	major := commandtest.GetPackage(t, "outdated/major", "v1.0.0")
	major.SetReleaseDate(now, true)
	minor := commandtest.GetPackage(t, "outdated/minor", "1.0.0")
	minor.SetReleaseDate(now.AddDate(-2, 0, 0), true)
	patch := commandtest.GetPackage(t, "outdated/patch", "1.0.0")
	// 14 days of 24 hours: AddDate would make it 13 days and 23
	// hours across a DST change ("last week").
	patch.SetReleaseDate(now.Add(-14*24*time.Hour), true)

	commandtest.CreateInstalledJSON(t, gbPkgs(p, major, minor, patch), nil, true)

	locked := commandtest.GetPackage(t, "vendor/locked", "3.0.0")
	locked.SetDescription(pkg.Str("description of locked package"))
	commandtest.CreateComposerLock(t, gbPkgs(locked), nil)

	appTester := gbRun(t, gbMerge(gbParams("command", "show"), cmd, true))

	return gbTrim(appTester)
}

func TestShowCommand_OutdatedFiltersAccordingToPlatformReqsAndWarns(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.0.0"),
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.1.0", "require", php.ArrayOf("ext-missing", "3")),
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.2.0", "require", php.ArrayOf("ext-missing", "3")),
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.3.0", "require", php.ArrayOf("ext-missing", "3")),
		),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/package", "1.1.0")), nil, true)

	appTester := gbRun(t, gbParams("command", "outdated"))
	gbAssertSame(t, `<warning>Cannot use vendor/package 1.1.0 as it requires ext-missing 3 which is missing from your platform.
Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
Everything up to date

Transitive dependencies not required in composer.json:
vendor/package 1.1.0 ~ 1.0.0`, gbTrim(appTester))

	appTester = gbRun(t, gbParams("command", "outdated", "--verbose", true))
	gbAssertSame(t, `<warning>Cannot use vendor/package's latest version 1.3.0 as it requires ext-missing 3 which is missing from your platform.
<warning>Cannot use vendor/package 1.2.0 as it requires ext-missing 3 which is missing from your platform.
<warning>Cannot use vendor/package 1.1.0 as it requires ext-missing 3 which is missing from your platform.
Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
Everything up to date

Transitive dependencies not required in composer.json:
vendor/package 1.1.0 ~ 1.0.0`, gbTrim(appTester))
}

func TestShowCommand_OutdatedFiltersAccordingToPlatformReqsWithoutWarningForHigherVersions(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.0.0"),
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.1.0"),
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.2.0"),
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.3.0", "require", php.ArrayOf("php", "^99")),
		),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/package", "1.1.0")), nil, true)

	appTester := gbRun(t, gbParams("command", "outdated"))
	gbAssertSame(t, `Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
Everything up to date

Transitive dependencies not required in composer.json:
vendor/package 1.1.0 <highlight>! 1.2.0</highlight>`, gbTrim(appTester))
}

func TestShowCommand_OutdatedStrictIgnoresPackagesWithoutAnInstallableVersion(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "vendor/needs-ext", "version", "1.0.0", "require", php.ArrayOf("ext-missing", "*")),
		),
		"require", php.ArrayOf("vendor/needs-ext", "^1.0"),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/needs-ext", "1.0.0")), nil, true)

	appTester := gbRun(t, gbParams("command", "outdated", "--strict", true))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	gbAssertSame(t, `<warning>Cannot use vendor/needs-ext's latest version 1.0.0 as it requires ext-missing * which is missing from your platform.

Direct dependencies required in composer.json:
Everything up to date

Transitive dependencies not required in composer.json:
Everything up to date`, gbTrim(appTester))

	appTester = gbRun(t, gbParams("command", "outdated", "--all", true, "--strict", true))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	gbContains(t, appTester.Display(true), "vendor/needs-ext 1.0.0 = 1.0.0")
}

func TestShowCommand_OutdatedStrictFailsForPackagesMissingFromAllRepositories(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", php.ListOf(),
		"require", php.ArrayOf("vendor/removed", "^1.0"),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/removed", "1.0.0")), nil, true)

	appTester := gbRun(t, gbParams("command", "outdated", "--strict", true))
	if code := appTester.StatusCode(); code != 1 {
		t.Errorf("exit code %d", code)
	}
	gbContains(t, appTester.Display(true), "vendor/removed 1.0.0 = [none matched]")
}

func TestShowCommand_OutdatedStrictFailsForAnOutdatedPackageNextToOneWithoutAnInstallableVersion(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "vendor/needs-ext", "version", "1.0.0", "require", php.ArrayOf("ext-missing", "*")),
			gbRepoPackage("name", "vendor/outdated", "version", "1.0.0"),
			gbRepoPackage("name", "vendor/outdated", "version", "1.1.0"),
		),
		"require", php.ArrayOf("vendor/needs-ext", "^1.0", "vendor/outdated", "^1.0"),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(
		commandtest.GetPackage(t, "vendor/needs-ext", "1.0.0"),
		commandtest.GetPackage(t, "vendor/outdated", "1.0.0"),
	), nil, true)

	appTester := gbRun(t, gbParams("command", "outdated", "--strict", true))
	if code := appTester.StatusCode(); code != 1 {
		t.Errorf("exit code %d", code)
	}
	gbAssertSame(t, `<warning>Cannot use vendor/needs-ext's latest version 1.0.0 as it requires ext-missing * which is missing from your platform.
Legend:
! patch or minor release available - update recommended
~ major release available - update possible

Direct dependencies required in composer.json:
vendor/outdated 1.0.0 <highlight>! 1.1.0</highlight>

Transitive dependencies not required in composer.json:
Everything up to date`, gbTrim(appTester))
}

func TestShowCommand_ShowDirectWithNameDoesNotShowTransientDependencies(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", php.NewArray(),
		"require", php.ArrayOf("direct/dependent", "*"),
	), nil, nil, true)

	direct := commandtest.GetPackage(t, "direct/dependent", "1.0.0")
	commandtest.CreateInstalledJSON(t, gbPkgs(direct, commandtest.GetPackage(t, "vendor/package", "1.0.0")), nil, true)

	commandtest.ConfigureLinks(t, direct, php.ArrayOf("require", php.ArrayOf("vendor/package", "*")))

	err := gbRunErr(t, gbParams("command", "show", "--direct", true, "package", "vendor/package"))
	if !gbIsInvalidArgument(err) {
		t.Errorf("expected an InvalidArgumentException, got %T", err)
	}
	gbAssertSame(t, `Package "vendor/package" is installed but not a direct dependent of the root package.`, err.Error())
}

func TestShowCommand_ShowDirectWithNameOnlyShowsDirectDependents(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", php.NewArray(),
		"require", php.ArrayOf("direct/dependent", "*"),
		"require-dev", php.ArrayOf("direct/dependent2", "*"),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(
		commandtest.GetPackage(t, "direct/dependent", "1.0.0"),
		commandtest.GetPackage(t, "direct/dependent2", "1.0.0"),
	), nil, true)

	appTester := gbRun(t, gbParams("command", "show", "--direct", true, "package", "direct/dependent"))
	gbAssertSame(t, "0", gbItoa(appTester.StatusCode()))
	gbContains(t, appTester.Display(true), "name     : direct/dependent\n")

	appTester = gbRun(t, gbParams("command", "show", "--direct", true, "package", "direct/dependent2"))
	gbAssertSame(t, "0", gbItoa(appTester.StatusCode()))
	gbContains(t, appTester.Display(true), "name     : direct/dependent2\n")
}

var leadingWord = regexp.MustCompile(`(?m)^(\w+)`)

func assertOnlyPlatformPackages(t *testing.T, output string) {
	t.Helper()
	// PHP iterates Regex::matchAll(...)->matches, i.e. the list of full
	// matches and the list of group 1, and checks element [1] of each:
	// the second line's first word, twice.
	matches := leadingWord.FindAllStringSubmatch(output, -1)
	if len(matches) < 2 {
		t.Fatalf("expected at least two lines, got %q", output)
	}
	for _, m := range matches[1] {
		if !repository.IsPlatformPackage(m) {
			t.Errorf("%q is not a platform package", m)
		}
	}
}

func TestShowCommand_ShowPlatformOnlyShowsPlatformPackages(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.0.0"),
		),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/package", "1.0.0")), nil, true)

	appTester := gbRun(t, gbParams("command", "show", "-p", true))
	assertOnlyPlatformPackages(t, gbTrim(appTester))
}

func TestShowCommand_ShowPlatformWorksWithoutComposerJson(t *testing.T) {
	commandtest.InitTempComposer(t, nil, nil, nil, true)
	if err := os.Remove("./composer.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove("./auth.json"); err != nil {
		t.Fatal(err)
	}

	// listing packages
	appTester := commandtest.GetApplicationTester(t)
	if _, err := appTester.Run(gbParams("command", "show", "-p", true), commandtest.Options{}); err != nil {
		t.Fatal(err)
	}
	assertOnlyPlatformPackages(t, gbTrim(appTester))

	// getting a single package
	if code, err := appTester.Run(gbParams("command", "show", "-p", true, "package", "php"), commandtest.Options{}); err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	if code, err := appTester.Run(gbParams("command", "show", "-p", true, "-f", "json", "package", "php"), commandtest.Options{}); err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}

	// listing packages as json: every entry in "platform", as Composer
	// lists them
	appTester = commandtest.GetApplicationTester(t)
	if code, err := appTester.Run(gbParams("command", "show", "-p", true, "-f", "json"), commandtest.Options{CaptureStderrSeparately: true}); err != nil || code != 0 {
		t.Fatalf("code %d, err %v", code, err)
	}
	var listing map[string][]map[string]any
	if err := gojson.Unmarshal([]byte(appTester.Display(true)), &listing); err != nil || len(listing) != 1 {
		t.Fatalf("not a platform listing (%v):\n%s", err, appTester.Display(true))
	}
	want := map[string]any{
		"name": "composer-plugin-api", "direct-dependency": false, "homepage": nil, "source": nil,
		"version": repository.PluginAPIVersion, "description": "The Composer Plugin API", "abandoned": false,
	}
	if !slices.ContainsFunc(listing["platform"], func(p map[string]any) bool { return reflect.DeepEqual(p, want) }) {
		t.Errorf("platform listing lacks %v:\n%s", want, appTester.Display(true))
	}
}

func TestShowCommand_OutdatedWithZeroMajor(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "zerozero/major", "description", "generic description", "version", "0.0.1"),
			gbRepoPackage("name", "zerozero/major", "description", "generic description", "version", "0.0.2"),
			gbRepoPackage("name", "zero/major", "description", "generic description", "version", "0.1.0"),
			gbRepoPackage("name", "zero/major", "description", "generic description", "version", "0.2.0"),
			gbRepoPackage("name", "zero/minor", "description", "generic description", "version", "0.1.0"),
			gbRepoPackage("name", "zero/minor", "description", "generic description", "version", "0.1.2"),
			gbRepoPackage("name", "zero/patch", "description", "generic description", "version", "0.1.2"),
			gbRepoPackage("name", "zero/patch", "description", "generic description", "version", "0.1.2.1"),
		),
		"require", php.ArrayOf(
			"zerozero/major", "^0.0.1",
			"zero/major", "^0.1",
			"zero/minor", "^0.1",
			"zero/patch", "^0.1",
		),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(
		commandtest.GetPackage(t, "zerozero/major", "0.0.1"),
		commandtest.GetPackage(t, "zero/major", "0.1.0"),
		commandtest.GetPackage(t, "zero/minor", "0.1.0"),
		commandtest.GetPackage(t, "zero/patch", "0.1.2"),
	), nil, true)

	appTester := gbRun(t, gbParams("command", "outdated", "--direct", true, "--patch-only", true))
	gbAssertSame(t, `Legend:
! patch or minor release available - update recommended
~ major release available - update possible
zero/patch 0.1.2 <highlight>! 0.1.2.1</highlight>`, gbTrim(appTester))

	appTester = gbRun(t, gbParams("command", "outdated", "--direct", true, "--minor-only", true))
	gbAssertSame(t, `Legend:
! patch or minor release available - update recommended
~ major release available - update possible
zero/minor 0.1.0 <highlight>! 0.1.2  </highlight>
zero/patch 0.1.2 <highlight>! 0.1.2.1</highlight>`, gbTrim(appTester))

	appTester = gbRun(t, gbParams("command", "outdated", "--direct", true, "--major-only", true))
	gbAssertSame(t, `Legend:
! patch or minor release available - update recommended
~ major release available - update possible
zero/major     0.1.0 ~ 0.2.0
zerozero/major 0.0.1 ~ 0.0.2`, gbTrim(appTester))
}

func TestShowCommand_ShowAllShowsAllSections(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "vendor/available", "description", "generic description", "version", "1.0.0"),
		),
	), nil, nil, true)

	installed := commandtest.GetPackage(t, "vendor/installed", "2.0.0")
	installed.SetDescription(pkg.Str("description of installed package"))
	commandtest.CreateInstalledJSON(t, gbPkgs(installed), nil, true)

	locked := commandtest.GetPackage(t, "vendor/locked", "3.0.0")
	locked.SetDescription(pkg.Str("description of locked package"))
	commandtest.CreateComposerLock(t, gbPkgs(locked), nil)

	appTester := gbRun(t, gbParams("command", "show", "--all", true))
	output, _, err := php.PregReplace(`{platform:(\n  .*)+}`, "platform: wiped", gbTrim(appTester), -1)
	if err != nil {
		t.Fatal(err)
	}

	gbAssertSame(t, `platform: wiped

locked:
  vendor/locked 3.0.0 description of locked package

available:
  vendor/available generic description

installed:
  vendor/installed 2.0.0 description of installed package`, output)
}

func TestShowCommand_ShowLicensedPackageAsJson(t *testing.T) {
	commandtest.InitTempComposer(t, nil, nil, nil, true)
	p := commandtest.GetPackage(t, "vendor/package", "1.0.0")
	p.SetLicense(php.ListOf("MIT"))
	commandtest.CreateInstalledJSON(t, gbPkgs(p), nil, true)
	appTester := gbRun(t, gbParams("command", "show", "package", "vendor/package", "--format", "json"))

	if appTester.StatusCode() != 0 {
		t.Fatalf("status %d: %s", appTester.StatusCode(), appTester.Display(false))
	}
	parsed, err := json.ParseJSON(appTester.Display(true), "")
	if err != nil {
		t.Fatal(err)
	}
	doc, ok := parsed.(*php.Array)
	if !ok {
		t.Fatalf("not an array: %v", parsed)
	}
	licenses, _ := doc.Get("licenses")
	got, err := php.JSONEncode(licenses, php.JSONUnescapedSlashes)
	if err != nil {
		t.Fatal(err)
	}
	gbAssertSame(t, `[{"name":"MIT License","osi":"MIT","url":"https://spdx.org/licenses/MIT.html#licenseText"}]`, got)
}

func TestShowCommand_LockedRequiresValidLockFile(t *testing.T) {
	commandtest.InitTempComposer(t, nil, nil, nil, true)
	err := gbRunErr(t, gbParams("command", "show", "--locked", true))
	gbContains(t, err.Error(), "A valid composer.json and composer.lock files is required to run this command with --locked")
}

func TestShowCommand_LockedShowsAllLocked(t *testing.T) {
	commandtest.InitTempComposer(t, nil, nil, nil, true)

	p := commandtest.GetPackage(t, "vendor/locked", "3.0.0")
	p.SetDescription(pkg.Str("description of locked package"))
	commandtest.CreateComposerLock(t, gbPkgs(p), nil)

	appTester := gbRun(t, gbParams("command", "show", "--locked", true))
	gbAssertSame(t, "vendor/locked 3.0.0 description of locked package", gbTrim(appTester))

	p2 := commandtest.GetPackage(t, "vendor/locked2", "2.0.0")
	p2.SetDescription(pkg.Str("description of locked2 package"))
	commandtest.CreateComposerLock(t, gbPkgs(p, p2), nil)

	appTester = gbRun(t, gbParams("command", "show", "--locked", true))
	gbAssertSame(t, `vendor/locked  3.0.0 description of locked package
vendor/locked2 2.0.0 description of locked2 package`, gbTrim(appTester))
}

func TestShowCommand_LockedPathOfPackageWhichIsNotInstalled(t *testing.T) {
	commandtest.InitTempComposer(t, nil, nil, nil, true)
	commandtest.CreateComposerLock(t, gbPkgs(commandtest.GetPackage(t, "vendor/locked", "3.0.0")), nil)

	appTester := gbRun(t, gbParams("command", "show", "--locked", true, "--path", true))
	showAssertStatus(t, appTester, 0)
	gbAssertSame(t, "vendor/locked null", gbTrim(appTester))

	appTester = gbRun(t, gbParams("command", "show", "--locked", true, "--path", true, "--format", "json"))
	showAssertStatus(t, appTester, 0)
	var listed struct {
		Locked []map[string]any `json:"locked"`
	}
	if err := gojson.Unmarshal([]byte(appTester.Display(true)), &listed); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{{"name": "vendor/locked", "direct-dependency": false, "homepage": nil, "source": nil, "path": nil, "abandoned": false}}
	if !reflect.DeepEqual(listed.Locked, want) {
		t.Errorf("locked = %#v, want %#v", listed.Locked, want)
	}

	appTester = gbRun(t, gbParams("command", "show", "--locked", true, "--path", true, "package", "vendor/locked"))
	showAssertStatus(t, appTester, 0)
	gbAssertSame(t, "vendor/locked null", gbTrim(appTester))

	appTester = gbRun(t, gbParams("command", "show", "--locked", true, "package", "vendor/locked"))
	showAssertStatus(t, appTester, 0)
	gbContains(t, appTester.Display(true), "\npath     : null\n")

	appTester = gbRun(t, gbParams("command", "show", "--locked", true, "package", "vendor/locked", "--format", "json"))
	showAssertStatus(t, appTester, 0)
	var single map[string]any
	if err := gojson.Unmarshal([]byte(appTester.Display(true)), &single); err != nil {
		t.Fatal(err)
	}
	if path, ok := single["path"]; !ok || path != nil {
		t.Errorf("path = %#v (set: %v), want null", path, ok)
	}
}

func TestShowCommand_InvalidOptionCombinations(t *testing.T) {
	const (
		direct = "The --direct (-D) option is not usable in combination with --all, --platform (-p) or --available (-a)"
		tree   = "The --tree (-t) option is not usable in combination with --all or --available (-a)"
		latest = "The --tree (-t) option is not usable in combination with --latest (-l)"
		path   = "The --tree (-t) option is not usable in combination with --path (-P)"
		only   = "Only one of --major-only, --minor-only or --patch-only can be used at once"
	)
	for _, tc := range []struct {
		params gbKV
		want   string
	}{
		{gbParams("command", "show", "--direct", true, "--all", true), direct},
		{gbParams("command", "show", "--direct", true, "--available", true), direct},
		{gbParams("command", "show", "--direct", true, "--platform", true), direct},
		{gbParams("command", "show", "--tree", true, "--all", true), tree},
		{gbParams("command", "show", "--tree", true, "--available", true), tree},
		{gbParams("command", "show", "--tree", true, "--latest", true), latest},
		{gbParams("command", "show", "--tree", true, "--path", true), path},
		{gbParams("command", "show", "--patch-only", true, "--minor-only", true), only},
		{gbParams("command", "show", "--patch-only", true, "--major-only", true), only},
		{gbParams("command", "show", "--minor-only", true, "--major-only", true), only},
		{gbParams("command", "show", "--minor-only", true, "--major-only", true, "--patch-only", true), only},
		{gbParams("command", "show", "--format", "test"), `Unsupported format "test". See help for supported formats.`},
	} {
		appTester := commandtest.GetApplicationTester(t)
		_, _ = appTester.Run(tc.params, commandtest.Options{CaptureStderrSeparately: true})
		if appTester.StatusCode() != 1 {
			t.Errorf("%v: status %d, want 1", tc.params, appTester.StatusCode())
		}
		if out := appTester.Display(true); out != "" {
			t.Errorf("%v: stdout %q, want none", tc.params, out)
		}
		if errOut := appTester.ErrorOutput(true); !strings.Contains(errOut, tc.want+"\n") {
			t.Errorf("%v: stderr lacks %q:\n%s", tc.params, tc.want, errOut)
		}
	}
}

func TestShowCommand_IgnoredOptionCombinations(t *testing.T) {
	commandtest.InitTempComposer(t, nil, nil, nil, true)

	appTester := gbRun(t, gbParams("command", "show", "--installed", true))
	gbContains(t, appTester.Display(true), `You are using the deprecated option "installed".`)

	appTester = gbRun(t, gbParams("command", "show", "--ignore", []string{"vendor/package"}))
	gbContains(t, appTester.Display(true), `You are using the option "ignore"`)
}

func TestShowCommand_SelfAndNameOnly(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf("name", "vendor/package", "version", "1.2.3"), nil, nil, true)

	appTester := gbRun(t, gbParams("command", "show", "--self", true, "--name-only", true))
	gbAssertSame(t, "vendor/package", gbTrim(appTester))
}

func TestShowCommand_SelfAndPackageCombination(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf("name", "vendor/package"), nil, nil, true)

	err := gbRunErr(t, gbParams("command", "show", "--self", true, "package", "vendor/package"))
	if !gbIsInvalidArgument(err) {
		t.Errorf("expected an InvalidArgumentException, got %T: %v", err, err)
	}
}

func TestShowCommand_Self(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	commandtest.InitTempComposer(t, php.ArrayOf("name", "vendor/package", "version", "1.2.3", "time", today), nil, nil, true)

	cwd := showWorkingDir(t)
	appTester := gbRun(t, gbParams("command", "show", "--self", true))
	expected := [][2]string{
		{"name", "vendor/package"},
		{"descrip.", ""},
		{"keywords", ""},
		{"versions", "* 1.2.3"},
		{"released", today + ", today"},
		{"type", "library"},
		{"homepage", ""},
		{"source", "[]  "},
		{"dist", "[]  "},
		{"path", cwd},
		{"names", "vendor/package"},
	}
	var lines []string
	for _, e := range expected {
		lines = append(lines, php.StrPad(e[0], 8, " ", php.StrPadRight)+" : "+e[1])
	}

	gbAssertSame(t, strings.Join(lines, "\n")+"\n", appTester.Display(true))
}

func TestShowCommand_SelfPathIsWorkingDir(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf("name", "vendor/package", "version", "1.2.3"), nil, nil, true)
	commandtest.CreateComposerLock(t, gbPkgs(commandtest.GetPackage(t, "vendor/locked", "3.0.0")), nil)
	cwd := showWorkingDir(t)

	appTester := gbRun(t, gbParams("command", "show", "--self", true, "--path", true))
	gbAssertSame(t, "vendor/package "+cwd, gbTrim(appTester))

	appTester = gbRun(t, gbParams("command", "show", "--self", true, "--format", "json"))
	var self map[string]any
	if err := gojson.Unmarshal([]byte(appTester.Display(true)), &self); err != nil {
		t.Fatal(err)
	}
	if self["path"] != cwd {
		t.Errorf("path = %#v, want %q", self["path"], cwd)
	}

	appTester = gbRun(t, gbParams("command", "show", "--locked", true, "--self", true, "--path", true))
	gbAssertSame(t, "vendor/locked null\nvendor/package "+cwd, gbTrim(appTester))
}

func TestShowCommand_SelfPathFollowsComposerEnv(t *testing.T) {
	commandtest.InitTempComposer(t, nil, nil, nil, true)
	if err := os.Mkdir("sub", 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("sub/composer.json", []byte(`{"name": "vendor/sub"}`), 0o666); err != nil {
		t.Fatal(err)
	}
	expected, ok := php.Realpath("sub")
	if !ok {
		t.Fatal("realpath(sub) failed")
	}

	t.Setenv("COMPOSER_ROOT_VERSION", pkg.DefaultPrettyVersion)
	t.Setenv("COMPOSER", "sub/composer.json")
	appTester := gbRun(t, gbParams("command", "show", "--self", true, "--path", true))
	gbAssertSame(t, "vendor/sub "+expected, gbTrim(appTester))
}

// showWorkingDir is getcwd().
func showWorkingDir(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	return cwd
}

func showAssertStatus(t *testing.T, appTester *commandtest.ApplicationTester, want int) {
	t.Helper()
	if appTester.StatusCode() != want {
		t.Errorf("status %d, want %d", appTester.StatusCode(), want)
	}
}

func TestShowCommand_NotInstalledError(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"require", php.ArrayOf("vendor/package", "1.0.0"),
		"require-dev", php.ArrayOf("vendor/package-dev", "1.0.0"),
	), nil, nil, true)
	appTester := gbRun(t, gbParams("command", "show"))
	gbContains(t, gbTrim(appTester), "No dependencies installed. Try running composer install or update.")
}

func TestShowCommand_NoDevOption(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"require", php.ArrayOf("vendor/package", "1.0.0"),
		"require-dev", php.ArrayOf("vendor/package-dev", "1.0.0"),
	), nil, nil, true)
	commandtest.CreateInstalledJSON(t, gbPkgs(
		commandtest.GetPackage(t, "vendor/package", "1.0.0"),
		commandtest.GetPackage(t, "vendor/package-dev", "1.0.0"),
	), nil, true)
	appTester := gbRun(t, gbParams("command", "show", "--no-dev", true))
	gbAssertSame(t, "vendor/package 1.0.0", gbTrim(appTester))
}

func TestShowCommand_PackageFilter(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"require", php.ArrayOf(
			"vendor/package", "1.0.0",
			"vendor/other-package", "1.0.0",
			"company/package", "1.0.0",
			"company/other-package", "1.0.0",
		),
	), nil, nil, true)
	commandtest.CreateInstalledJSON(t, gbPkgs(
		commandtest.GetPackage(t, "vendor/package", "1.0.0"),
		commandtest.GetPackage(t, "vendor/other-package", "1.0.0"),
		commandtest.GetPackage(t, "company/package", "1.0.0"),
		commandtest.GetPackage(t, "company/other-package", "1.0.0"),
	), nil, true)

	output := gbTrim(gbRun(t, gbParams("command", "show", "package", "vendor/package")))
	gbContains(t, output, "vendor/package")
	gbNotContains(t, output, "vendor/other-package")
	gbNotContains(t, output, "company/package")
	gbNotContains(t, output, "company/other-package")

	output = gbTrim(gbRun(t, gbParams("command", "show", "package", "company/*", "--name-only", true)))
	gbNotContains(t, output, "vendor/package")
	gbNotContains(t, output, "vendor/other-package")
	gbContains(t, output, "company/package")
	gbContains(t, output, "company/other-package")
}

func TestShowCommand_NotExistingPackage(t *testing.T) {
	cases := []struct {
		name     string
		pkg      string
		options  gbKV
		expected string
	}{
		{"package with no options", "not/existing", nil, `Package "not/existing" not found, try using --available (-a) to show all available packages.`},
		{"package with --all option", "not/existing", gbParams("--all", true), `Package "not/existing" not found.`},
		{"package with --locked option", "not/existing", gbParams("--locked", true), `Package "not/existing" not found in lock file, try using --available (-a) to show all available packages.`},
		{"platform with --platform", "ext-nonexisting", gbParams("--platform", true), `Package "ext-nonexisting" not found, try using --available (-a) to show all available packages.`},
		{"platform without --platform", "ext-nonexisting", nil, `Package "ext-nonexisting" not found, try using --platform (-p) to show platform packages, try using --available (-a) to show all available packages.`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commandtest.InitTempComposer(t, php.ArrayOf("require", php.ArrayOf("vendor/package", "1.0.0")), nil, nil, true)
			p := commandtest.GetPackage(t, "vendor/package", "1.0.0")
			commandtest.CreateInstalledJSON(t, gbPkgs(p), nil, true)
			commandtest.CreateComposerLock(t, gbPkgs(p), nil)

			err := gbRunErr(t, gbMerge(gbParams("command", "show", "package", tc.pkg), tc.options, false))
			if !strings.HasPrefix(err.Error(), tc.expected) {
				t.Errorf("error %q does not start with %q", err.Error(), tc.expected)
			}
		})
	}
}

func TestShowCommand_NotExistingPackageWithWorkingDir(t *testing.T) {
	dir := commandtest.InitTempComposer(t, php.ArrayOf("require", php.ArrayOf("vendor/package", "1.0.0")), nil, nil, true)
	commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/package", "1.0.0")), nil, true)

	err := gbRunErr(t, gbParams("command", "show", "package", "not/existing", "--working-dir", dir))
	expected := `Package "not/existing" not found in ` + dir + `/composer.json, try using --available (-a) to show all available packages.`
	if !strings.HasPrefix(err.Error(), expected) {
		t.Errorf("error %q does not start with %q", err.Error(), expected)
	}
}

func TestShowCommand_SpecificPackageAndTree(t *testing.T) {
	cases := []struct {
		name     string
		packages func(t *testing.T) []pkg.PackageInterface
		options  gbKV
		expected string
	}{
		{"just package", func(t *testing.T) []pkg.PackageInterface {
			return gbPkgs(commandtest.GetPackage(t, "vendor/package", "1.0.0"))
		}, nil, "vendor/package 1.0.0"},
		{"package with one package requirement", func(t *testing.T) []pkg.PackageInterface {
			p := commandtest.GetPackage(t, "vendor/package", "1.0.0")
			p.SetRequires(pkg.LinksOf(gbLink(t, "vendor/package", "vendor/required-package", "1.0.0")))

			return gbPkgs(p)
		}, nil, "vendor/package 1.0.0\n`--vendor/required-package 1.0.0"},
		{"package with platform requirement", func(t *testing.T) []pkg.PackageInterface {
			p := commandtest.GetPackage(t, "vendor/package", "1.0.0")
			p.SetRequires(pkg.LinksOf(gbLink(t, "vendor/package", "php", "8.2.0")))

			return gbPkgs(p)
		}, nil, "vendor/package 1.0.0\n`--php 8.2.0"},
		{"package with json format", func(t *testing.T) []pkg.PackageInterface {
			return gbPkgs(commandtest.GetPackage(t, "vendor/package", "1.0.0"))
		}, gbParams("--format", "json"), `{
    "installed": [
        {
            "name": "vendor/package",
            "version": "1.0.0",
            "description": null
        }
    ]
}`},
		{"package with json format includes installed version of requirements", func(t *testing.T) []pkg.PackageInterface {
			pgk := commandtest.GetPackage(t, "vendor/package", "1.0.0")
			pgk.SetRequires(pkg.LinksOf(showRequireLink(t, "vendor/package", "vendor/required-package", "1.0.0", "^1.0")))

			required := commandtest.GetPackage(t, "vendor/required-package", "1.2.0")
			required.SetRequires(pkg.LinksOf(showRequireLink(t, "vendor/required-package", "vendor/sub-dependency", "2.0.0", "^2.0")))

			subDependency := commandtest.GetPackage(t, "vendor/sub-dependency", "2.5.0")

			return gbPkgs(pgk, required, subDependency)
		}, gbParams("--format", "json"), `{
    "installed": [
        {
            "name": "vendor/package",
            "version": "1.0.0",
            "description": null,
            "requires": [
                {
                    "name": "vendor/required-package",
                    "version": "^1.0",
                    "installed": "1.2.0",
                    "requires": [
                        {
                            "name": "vendor/sub-dependency",
                            "version": "^2.0",
                            "installed": "2.5.0"
                        }
                    ]
                }
            ]
        }
    ]
}`},
		{"package with json format reports installed version of a provided requirement", func(t *testing.T) []pkg.PackageInterface {
			pgk := commandtest.GetPackage(t, "vendor/package", "1.0.0")
			pgk.SetRequires(pkg.LinksOf(showRequireLink(t, "vendor/package", "vendor/virtual", "1.0.0", "^1.0")))

			provider := commandtest.GetPackage(t, "vendor/provider", "3.0.0")
			commandtest.ConfigureLinks(t, provider, php.ArrayOf("provide", php.ArrayOf("vendor/virtual", "^1.0")))

			return gbPkgs(pgk, provider)
		}, gbParams("--format", "json"), `{
    "installed": [
        {
            "name": "vendor/package",
            "version": "1.0.0",
            "description": null,
            "requires": [
                {
                    "name": "vendor/virtual",
                    "version": "^1.0",
                    "installed": "3.0.0"
                }
            ]
        }
    ]
}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commandtest.InitTempComposer(t, php.ArrayOf("require", php.ArrayOf("vendor/package", "1.0.0")), nil, nil, true)
			commandtest.CreateInstalledJSON(t, tc.packages(t), nil, true)

			appTester := gbRun(t, gbMerge(gbParams("command", "show", "package", "vendor/package", "--tree", true), tc.options, false))
			gbAssertSame(t, tc.expected, gbTrim(appTester))
		})
	}
}

// showRequireLink is new Link($source, $target, getVersionConstraint('>=',
// $version), Link::TYPE_REQUIRE, $pretty).
func showRequireLink(t *testing.T, source, target, version, pretty string) *pkg.Link {
	t.Helper()
	normalized, err := pkg.NewVersionParser().Normalize(version)
	if err != nil {
		t.Fatal(err)
	}
	c := semver.NewConstraintOp(semver.OpGE, normalized)
	c.SetPrettyString(">= " + version)

	return pkg.NewLink(source, target, c, pkg.TypeRequire, pkg.Str(pretty))
}

func TestShowCommand_NameOnlyPrintsNoTrailingWhitespace(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			// CAUTION: package names matter - output is sorted, and we want shorter before longer ones
			gbRepoPackage("name", "vendor/apackage", "description", "generic description", "version", "1.0.0"),
			gbRepoPackage("name", "vendor/apackage", "description", "generic description", "version", "1.1.0"),
			gbRepoPackage("name", "vendor/longpackagename", "description", "generic description", "version", "1.0.0"),
			gbRepoPackage("name", "vendor/longpackagename", "description", "generic description", "version", "1.1.0"),
			gbRepoPackage("name", "vendor/somepackage", "description", "generic description", "version", "1.0.0"),
		),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(
		commandtest.GetPackage(t, "vendor/apackage", "1.0.0"),
		commandtest.GetPackage(t, "vendor/longpackagename", "1.0.0"),
		commandtest.GetPackage(t, "vendor/somepackage", "1.0.0"),
	), nil, true)

	appTester := gbRun(t, gbParams("command", "show", "-N", true))
	gbAssertSame(t, `vendor/apackage
vendor/longpackagename
vendor/somepackage`, gbTrim(appTester))

	appTester = gbRun(t, gbParams("command", "show", "--outdated", true, "-N", true))
	gbAssertSame(t, `Legend:
! patch or minor release available - update recommended
~ major release available - update possible
vendor/apackage
vendor/longpackagename`, gbTrim(appTester))
}

// A type exists in show's listing only once a package is added to it, as
// PHP's $packages[$type] does: a repository that contributes nothing (no
// packages, a filter or --direct matching none) leaves no empty type for
// --format=json to print or for -o/-l to report on.
func TestShowCommand_TypesWithoutPackagesAreLeftOut(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(
			gbRepoPackage("name", "vendor/package", "version", "1.0.0"),
			gbRepoPackage("name", "vendor/dependency", "version", "1.0.0"),
		),
		"require", php.ArrayOf("vendor/package", "1.0.0"),
	), nil, nil, true)
	commandtest.CreateInstalledJSON(t, gbPkgs(
		commandtest.GetPackage(t, "vendor/package", "1.0.0"),
		commandtest.GetPackage(t, "vendor/dependency", "1.0.0"),
	), nil, true)
	commandtest.CreateComposerLock(t, gbPkgs(
		commandtest.GetPackage(t, "vendor/package", "1.0.0"),
		commandtest.GetPackage(t, "vendor/dependency", "1.0.0"),
	), nil)

	for _, c := range []struct {
		params gbKV
		want   string
	}{
		{gbParams("command", "show", "package", "nomatch*", "--format", "json"), "[]"},
		{gbParams("command", "show", "package", "nomatch*", "--platform", true, "--format", "json"), "[]"},
		{gbParams("command", "show", "package", "nomatch*", "--locked", true, "--format", "json"), "[]"},
		{gbParams("command", "show", "package", "nomatch*", "--available", true, "--format", "json"), "[]"},
		{gbParams("command", "show", "package", "vendor/dep*", "--direct", true, "--format", "json"), "[]"},
		{gbParams("command", "show", "package", "nomatch/*", "--outdated", true), ""},
		{gbParams("command", "show", "package", "nomatch/*", "--latest", true), ""},
		// A package that is added, then skipped as up to date, keeps its
		// type.
		{gbParams("command", "outdated", "--format", "json"), "{\n    \"installed\": []\n}"},
		{gbParams("command", "outdated", "--locked", true, "--format", "json"), "{\n    \"locked\": []\n}"},
	} {
		if got := gbTrim(gbRun(t, c.params)); got != c.want {
			t.Errorf("%v: got %q, want %q", c.params, got, c.want)
		}
	}
}

func TestShowCommand_EmptyProjectListsNoType(t *testing.T) {
	commandtest.InitTempComposer(t, nil, nil, nil, true)

	for _, params := range []gbKV{
		gbParams("command", "show", "--format", "json"),
		gbParams("command", "outdated", "--format", "json"),
	} {
		if got := gbTrim(gbRun(t, params)); got != "[]" {
			t.Errorf("%v: got %q, want []", params, got)
		}
	}
}

// showCooldownProject ports initProjectWithCooldownPeriod: vendor/package
// published at versions (version => published-time, the default when nil),
// required with `*` and a one week cooldown policy, installed at
// installedVersion.
func showCooldownProject(t *testing.T, installedVersion string, versions *php.Array) {
	t.Helper()
	if versions == nil {
		versions = php.ArrayOf(
			"1.0.0", "2020-01-01T00:00:00+00:00",
			"1.1.0", "2020-02-01T00:00:00+00:00",
			"2.0.0", "2999-01-01T00:00:00+00:00",
		)
	}
	var packages []*php.Array
	for version, publishedTime := range versions.All() {
		packages = append(packages, gbRepoPackage(
			"name", "vendor/package",
			"description", "generic description",
			"version", version.String(),
			"published-time", publishedTime,
		))
	}

	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(packages...),
		"require", php.ArrayOf("vendor/package", "*"),
		"config", php.ArrayOf("policy", php.ArrayOf("cooldown", php.ArrayOf("period", "1 week"))),
	), nil, nil, true)

	commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/package", installedVersion)), nil, true)
}

// showAssertMatches is assertMatchesRegularExpression.
func showAssertMatches(t *testing.T, pattern, s string) {
	t.Helper()
	if !regexp.MustCompile(pattern).MatchString(s) {
		t.Errorf("%q does not match %q", s, pattern)
	}
}

func TestShowCommand_OutdatedShowsTheInstallableUpdateAlongsideAReleaseStillInTheCooldownPeriod(t *testing.T) {
	showCooldownProject(t, "1.0.0", nil)

	appTester := gbRun(t, gbParams("command", "outdated", "--strict", true))
	if code := appTester.StatusCode(); code != 1 {
		t.Errorf("exit code %d", code)
	}
	display := appTester.Display(true)
	gbContains(t, display, "c newer release still in the cooldown period - not installable yet")
	showAssertMatches(t, `(?m)^vendor/package 1\.0\.0 <highlight>! 1\.1\.0 \(2\.0\.0 in \d+d(?: \d+h)?\)</highlight>`, display)

	appTester = gbRun(t, gbParams("command", "outdated", "--format", "json"))
	var json map[string][]map[string]any
	if err := gojson.Unmarshal([]byte(appTester.Display(true)), &json); err != nil {
		t.Fatal(err)
	}
	entry := json["installed"][0]
	if entry["latest"] != "1.1.0" || entry["latest-status"] != "semver-safe-update" || entry["cooldown-latest"] != "2.0.0" {
		t.Errorf("unexpected entry %v", entry)
	}
	if _, ok := entry["cooldown-available-in"]; !ok {
		t.Errorf("no cooldown-available-in in %v", entry)
	}

	appTester = gbRun(t, gbParams("command", "show", "package", "vendor/package", "--latest", true))
	display = appTester.Display(true)
	showAssertMatches(t, `(?m)^latest   : <highlight>1\.1\.0</highlight>$`, display)
	showAssertMatches(t, `(?m)^cooldown : 2\.0\.0 \(still in the cooldown period, \d+ days?(?: \d+ hours?)? left\)$`, display)
}

func TestShowCommand_OutdatedIgnoresWithheldReleasesOlderThanTheInstallableUpdate(t *testing.T) {
	showCooldownProject(t, "1.0.0", php.ArrayOf(
		"1.0.0", "2020-01-01T00:00:00+00:00",
		"1.0.1", "2999-01-01T00:00:00+00:00",
		"1.1.0", "2020-02-01T00:00:00+00:00",
	))

	appTester := gbRun(t, gbParams("command", "outdated"))
	display := appTester.Display(true)
	gbContains(t, display, "vendor/package 1.0.0 <highlight>! 1.1.0</highlight>")
	gbNotContains(t, display, "1.0.1")
}

func TestShowCommand_OutdatedShowsAReleaseStillInTheCooldownPeriodOnceOnTheNewestInstallableVersion(t *testing.T) {
	showCooldownProject(t, "1.1.0", nil)

	// listed with the time left, but not counted as outdated since it cannot be installed yet
	appTester := gbRun(t, gbParams("command", "outdated", "--strict", true))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	showAssertMatches(t, `(?m)^vendor/package 1\.1\.0 c 2\.0\.0 \(\d+d(?: \d+h)? left\)`, appTester.Display(true))

	appTester = gbRun(t, gbParams("command", "outdated", "--format", "json"))
	var json map[string][]map[string]any
	if err := gojson.Unmarshal([]byte(appTester.Display(true)), &json); err != nil {
		t.Fatal(err)
	}
	entry := json["installed"][0]
	if entry["latest"] != "2.0.0" || entry["latest-status"] != "cooldown" {
		t.Errorf("unexpected entry %v", entry)
	}
	// the release date stays the package-supplied one, which this fixture does not set
	if entry["latest-release-date"] != "" {
		t.Errorf("latest-release-date %v", entry["latest-release-date"])
	}
	if _, ok := entry["cooldown-available-in"]; !ok {
		t.Errorf("no cooldown-available-in in %v", entry)
	}

	// overriding the period shows the newest release regardless of the policy
	appTester = gbRun(t, gbParams("command", "outdated", "--cooldown-period", "0"))
	display := appTester.Display(true)
	gbContains(t, display, "vendor/package 1.1.0 ~ 2.0.0")
	gbNotContains(t, display, "cooldown period")
}

func TestShowCommand_OutdatedIgnoresWithheldBackportsOlderThanTheInstalledVersion(t *testing.T) {
	showCooldownProject(t, "2.0.0", php.ArrayOf(
		"1.9.5", "2999-01-01T00:00:00+00:00",
		"2.0.0", "2020-01-01T00:00:00+00:00",
		"2.0.1", "2999-06-01T00:00:00+00:00",
	))

	appTester := gbRun(t, gbParams("command", "outdated", "--strict", true))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	// the backport clears first but is older than what is installed, so the newer release is the one shown
	showAssertMatches(t, `(?m)^vendor/package 2\.0\.0 c 2\.0\.1 \(\d+d(?: \d+h)? left\)`, appTester.Display(true))
}

func TestShowCommand_OutdatedTreatsAnInstalledVersionStillInTheCooldownPeriodAsUpToDate(t *testing.T) {
	showCooldownProject(t, "1.1.0", php.ArrayOf(
		"1.0.0", "2020-01-01T00:00:00+00:00",
		"1.1.0", "2999-01-01T00:00:00+00:00",
	))

	// the selector cannot offer 1.1.0, but falling back to 1.0.0 would be a downgrade, not an update
	appTester := gbRun(t, gbParams("command", "outdated", "--strict", true))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	display := appTester.Display(true)
	gbNotContains(t, display, "1.0.0")
	gbNotContains(t, display, "[none matched]")
}

// showRangeOnlyOptions ports provideRangeOnlyOptions.
var showRangeOnlyOptions = []string{"--minor-only", "--patch-only"}

// showDevBranchCooldownProject ports initProjectWithDevBranchAndCooldownPeriod:
// vendor/package published at versions, required with ^1.0 under
// minimum-stability dev, prefer-stable and a one week cooldown policy.
func showDevBranchCooldownProject(t *testing.T, versions ...*php.Array) {
	t.Helper()
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", gbPackageRepo(versions...),
		"require", php.ArrayOf("vendor/package", "^1.0"),
		"minimum-stability", "dev",
		"prefer-stable", true,
		"config", php.ArrayOf("policy", php.ArrayOf("cooldown", php.ArrayOf("period", "1 week"))),
	), nil, nil, true)
}

func TestShowCommand_OutdatedRangeOnlyDoesNotOfferTheDevBranchWhenTheInstalledVersionIsStillInTheCooldownPeriod(t *testing.T) {
	for _, option := range showRangeOnlyOptions {
		t.Run(option, func(t *testing.T) {
			showDevBranchCooldownProject(t,
				gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.0.0", "published-time", "2020-01-01T00:00:00+00:00"),
				gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.1.0", "published-time", "2999-01-01T00:00:00+00:00"),
				gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.1.1", "published-time", "2999-02-01T00:00:00+00:00"),
				gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.1.x-dev"),
			)
			commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/package", "1.1.0")), nil, true)

			// no stable release in range is installable yet, so prefer-stable falls back to 1.1.x-dev, which is no update
			appTester := gbRun(t, gbParams("command", "outdated", "--strict", true, option, true))
			if code := appTester.StatusCode(); code != 0 {
				t.Errorf("exit code %d", code)
			}
			display := appTester.Display(true)
			gbNotContains(t, display, "1.1.x-dev")
			showAssertMatches(t, `(?m)^vendor/package 1\.1\.0 c 1\.1\.1 \(\d+d(?: \d+h)? left\)`, display)
		})
	}
}

func TestShowCommand_OutdatedRangeOnlyOffersTheDevBranchWhenTheInstalledVersionIsGone(t *testing.T) {
	for _, option := range showRangeOnlyOptions {
		t.Run(option, func(t *testing.T) {
			showDevBranchCooldownProject(t,
				gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.1.1", "published-time", "2999-02-01T00:00:00+00:00"),
				gbRepoPackage("name", "vendor/package", "description", "generic description", "version", "1.1.x-dev"),
			)
			commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/package", "1.1.0")), nil, true)

			// update would move to 1.1.x-dev, and the withheld 1.1.1 is older than it so it is not mentioned
			appTester := gbRun(t, gbParams("command", "outdated", "--strict", true, option, true))
			if code := appTester.StatusCode(); code != 1 {
				t.Errorf("exit code %d", code)
			}
			gbContains(t, appTester.Display(true), "vendor/package 1.1.0 <highlight>! 1.1.x-dev</highlight>\n")
		})
	}
}

func TestShowCommand_ShowingASinglePackageMentionsAReleaseStillInTheCooldownPeriod(t *testing.T) {
	showCooldownProject(t, "1.1.0", nil)

	appTester := gbRun(t, gbParams("command", "show", "package", "vendor/package", "--latest", true))
	showAssertMatches(t, `(?m)^latest   : 2\.0\.0 \(still in the cooldown period, \d+ days?(?: \d+ hours?)? left\)$`, appTester.Display(true))

	appTester = gbRun(t, gbParams("command", "show", "package", "vendor/package", "--latest", true, "--format", "json"))
	var json map[string]any
	if err := gojson.Unmarshal([]byte(appTester.Display(true)), &json); err != nil {
		t.Fatal(err)
	}
	if json["latest"] != "2.0.0" || json["latest-status"] != "cooldown" {
		t.Errorf("unexpected json %v", json)
	}
	if _, ok := json["cooldown-available-in"]; !ok {
		t.Errorf("no cooldown-available-in in %v", json)
	}
}

func TestShowCommand_VersionIsPrintedLiterally(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", php.NewArray(),
		"require", php.ArrayOf("vendor/pkg", "*"),
	), nil, nil, true)
	commandtest.CreateInstalledJSON(t, gbPkgs(commandtest.GetPackage(t, "vendor/pkg", "dev-<fg=foo>x</>")), nil, true)

	appTester := gbRun(t, gbParams("command", "show", "package", "vendor/pkg"))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	gbContains(t, appTester.Display(true), "versions : * dev-<fg=foo>x</>")
}

func TestShowCommand_PackageMetadataIsPrintedLiterally(t *testing.T) {
	commandtest.InitTempComposer(t, php.ArrayOf(
		"repositories", php.NewArray(),
		"require", php.ArrayOf("vendor/pkg", "*"),
	), nil, nil, true)
	p := commandtest.GetPackage(t, "vendor/pkg", "1.0.0")
	p.SetDescription(pkg.Str("A <fg=foo>description</>"))
	p.SetKeywords(php.ListOf("<href=https://example.org>keyword</>"))
	p.SetHomepage(pkg.Str("<fg=foo>https://example.org</>"))
	p.SetSupport(php.ArrayOf("issues", "<error>https://example.org</error>"))
	p.SetSuggests(php.ArrayOf("other/pkg", "<fg=foo>reason</>"))
	p.SetLicense(php.ListOf("<fg=foo>MIT</>"))
	p.SetAbandoned("<fg=foo>new/pkg</>")
	commandtest.CreateInstalledJSON(t, gbPkgs(p), nil, true)

	appTester := gbRun(t, gbParams("command", "show", "package", "vendor/pkg"))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	output := appTester.Display(true)
	for _, want := range []string{
		"descrip. : A <fg=foo>description</>",
		"keywords : <href=https://example.org>keyword</>",
		"homepage : <fg=foo>https://example.org</>",
		"issues : <error>https://example.org</error>",
		"other/pkg <fg=foo>reason</>",
		"license  : <fg=foo>MIT</>",
		"The author suggests using the <fg=foo>new/pkg</> package instead.",
	} {
		gbContains(t, output, want)
	}

	appTester = gbRun(t, gbParams("command", "show"))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	gbContains(t, appTester.Display(true), "A <fg=foo>description</>")

	appTester = gbRun(t, gbParams("command", "show", "--tree", true))
	if code := appTester.StatusCode(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	gbContains(t, appTester.Display(true), "vendor/pkg 1.0.0 A <fg=foo>description</>")
}
