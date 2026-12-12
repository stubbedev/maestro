package upstream

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestUpstream_Constants: each constant has the form its readers (and
// tools/upstream/bump.sh) expect.
func TestUpstream_Constants(t *testing.T) {
	version := `^\d+\.\d+\.\d+(-(alpha|beta|RC)\d+)?$`
	for _, c := range []struct{ name, value, pattern string }{
		{"ComposerVersion", ComposerVersion, version},
		{"ComposerReleaseDate", ComposerReleaseDate, `^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d$`},
		{"ComposerPharSHA256", ComposerPharSHA256, `^[0-9a-f]{64}$`},
		{"PluginAPIVersion", PluginAPIVersion, version},
		{"RuntimeAPIVersion", RuntimeAPIVersion, version},
	} {
		if !regexp.MustCompile(c.pattern).MatchString(c.value) {
			t.Errorf("%s = %q, want the form %s", c.name, c.value, c.pattern)
		}
	}
}

// TestUpstream_NamesOnlyThePin: the tools run the pinned Composer from
// .ref/composer and internal/ ports it, so neither names another release
// as what it runs or ports (docs/PORTING.md, "Following upstream"). Only
// statements about Composer's history name other releases, in the phrasings
// historical allows.
func TestUpstream_NamesOnlyThePin(t *testing.T) {
	named := regexp.MustCompile(`\bComposer` + versionSeparator + `v?(\d+\.\d+(?:\.\d+)?(?:-(?:alpha|beta|RC)\d+)?)\b`)
	historical := regexp.MustCompile(`\b(?:since|before|will be removed in) Composer \d+\.\d+(?:\.\d+)?\b|\bComposer \d+\.\d+(?:\.\d+)?(?: dropped support\b| LTS\b|\+)`)
	for _, root := range []string{"../../tools", "../../internal"} {
		walkSources(t, root, func(path string, data []byte) {
			for _, m := range named.FindAllSubmatch(historical.ReplaceAll(data, nil), -1) {
				if string(m[1]) != ComposerVersion {
					t.Errorf("%s names %q; the pinned release is %s", path, m[0], ComposerVersion)
				}
			}
		})
	}
}

// versionSeparator is what may stand between a name and the version it
// names: spaces, and the comment markers of a comment wrapped between them.
const versionSeparator = `(?:\s|//|\*|#)+`

// generated finds the header of a generated Go file.
var generated = regexp.MustCompile(`\A// Code generated `)

// TestUpstream_NameOnlyLockedLibraries: a library version the tools or
// internal/ name is the one the pinned Composer's composer.lock locks,
// since the tools run the libraries from .ref, internal/ ports them and
// the generated files are made from them. Only statements about a
// library's history name other releases, in the phrasings historical
// allows. It needs .ref/composer (`ref-sync`).
func TestUpstream_NameOnlyLockedLibraries(t *testing.T) {
	const lockFile = "../../.ref/composer/composer.lock"
	data, err := os.ReadFile(lockFile)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("no .ref/composer; run ref-sync")
	}
	if err != nil {
		t.Fatalf("reading %s: %v", lockFile, err)
	}
	var lock struct {
		Packages    []struct{ Name, Version string } `json:"packages"`
		PackagesDev []struct{ Name, Version string } `json:"packages-dev"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		t.Fatalf("parsing %s: %v", lockFile, err)
	}
	packages := slices.Concat(lock.Packages, lock.PackagesDev)
	locked := make(map[string]string, len(packages))
	names := make([]string, 0, len(packages))
	for _, p := range packages {
		locked[p.Name] = strings.TrimPrefix(p.Version, "v")
		names = append(names, regexp.QuoteMeta(p.Name))
	}
	name := `\b(` + strings.Join(names, "|") + `)` + versionSeparator + `v?(\d+\.\d+(?:\.\d+)?)\b`
	named := regexp.MustCompile(name)
	historical := regexp.MustCompile(`\bbackport` + versionSeparator + `of` + versionSeparator + name + `'s\b`)
	for _, root := range []string{"../../tools", "../../internal"} {
		walkSources(t, root, func(path string, data []byte) {
			for _, m := range named.FindAllSubmatch(historical.ReplaceAll(data, nil), -1) {
				name, version := string(m[1]), string(m[2])
				if want := locked[name]; version != want && !strings.HasPrefix(want, version+".") {
					t.Errorf("%s names %q; the pinned Composer locks %s %s", path, m[0], name, want)
				}
			}
		})
	}
}

// walkSources calls visit with every file under root outside testdata.
func walkSources(t *testing.T, root string, visit func(path string, data []byte)) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}

			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		visit(path, data)

		return nil
	})
	if err != nil {
		t.Fatalf("reading %s: %v", root, err)
	}
}
