package upstream

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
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

// TestUpstream_ToolsNameOnlyThePin: the tools run the pinned Composer from
// .ref/composer, so none of them names another release (docs/PORTING.md,
// "Following upstream").
func TestUpstream_ToolsNameOnlyThePin(t *testing.T) {
	named := regexp.MustCompile(`\bComposer v?(\d+\.\d+(?:\.\d+)?(?:-(?:alpha|beta|RC)\d+)?)\b`)
	err := filepath.WalkDir("../../tools", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range named.FindAllSubmatch(data, -1) {
			if string(m[1]) != ComposerVersion {
				t.Errorf("%s names %q; the pinned release is %s", path, m[0], ComposerVersion)
			}
		}

		return nil
	})
	if err != nil {
		t.Fatalf("reading tools/: %v", err)
	}
}
