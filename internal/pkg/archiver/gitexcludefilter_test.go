package archiver

import (
	"os"
	"testing"
)

// Ports tests/Composer/Test/Package/Archiver/GitExcludeFilterTest.php.

func TestGitExcludeFilter_PatternEscape(t *testing.T) {
	for _, c := range []struct {
		ignore string
		want   *ExcludePattern
	}{
		{"app/config/parameters.yml export-ignore", &ExcludePattern{`{(?=[^\.])app/(?=[^\.])config/(?=[^\.])parameters\.yml(?=$|/)}`, false, false}},
		{"app/config/parameters.yml -export-ignore", &ExcludePattern{`{(?=[^\.])app/(?=[^\.])config/(?=[^\.])parameters\.yml(?=$|/)}`, true, false}},
		{"!x export-ignore text", nil},
		{"!x export-ignore", nil},
		{"[attr]m export-ignore text", nil},
		{"[attr] export-ignore", &ExcludePattern{`{/(?=[^\.])[attr](?=$|/)}`, false, false}},
	} {
		filter, err := NewGitExcludeFilter("/")
		if err != nil {
			t.Fatal(err)
		}

		got, ok := filter.ParseGitAttributesLine(c.ignore)
		if c.want == nil {
			if ok {
				t.Errorf("ParseGitAttributesLine(%q) = %+v, want null", c.ignore, got)
			}

			continue
		}

		if !ok || got != *c.want {
			t.Errorf("ParseGitAttributesLine(%q) = %+v, %v, want %+v", c.ignore, got, ok, *c.want)
		}
	}
}

func TestGitExcludeFilter_ExportIgnoreRules(t *testing.T) {
	for name, c := range map[string]struct {
		attributes string
		want       map[string]bool
	}{
		"set alongside another attribute": {
			"phpstan-baseline.neon export-ignore linguist-generated=true\nfile text export-ignore\n",
			map[string]bool{"/phpstan-baseline.neon": true, "/file": true},
		},
		"later attributes override earlier attributes": {
			"file export-ignore -export-ignore text\nfile2 -export-ignore export-ignore text\nreset export-ignore !export-ignore\nvalue export-ignore export-ignore=false\n",
			map[string]bool{"/file": false, "/file2": true, "/reset": false, "/value": false},
		},
		"later matching lines override each export-ignore state": {
			"*.txt export-ignore\nunset.txt -export-ignore text\nreset.txt !export-ignore text\nvalue.txt export-ignore=false text\npreserve.txt text linguist-generated=true\n",
			map[string]bool{"/unset.txt": false, "/reset.txt": false, "/value.txt": false, "/preserve.txt": true},
		},
		"reset as the only attribute": {
			"*.txt export-ignore\nkeep.txt !export-ignore\n",
			map[string]bool{"/keep.txt": false, "/other.txt": true},
		},
		"value as the only attribute": {
			"*.txt export-ignore\nkeep.txt export-ignore=x\n",
			map[string]bool{"/keep.txt": false, "/other.txt": true},
		},
		"quoted paths use Git escapes": {
			`"quoted file" text export-ignore` + "\n" + `"escaped\040file" export-ignore text`,
			map[string]bool{"/quoted file": true, "/quoted": false, "/escaped file": true},
		},
		"quoted word with a single attribute": {
			`"plain" export-ignore`,
			map[string]bool{"/plain": true, `/"plain"`: false},
		},
		"escaped space with a single attribute": {
			`"escaped\040file" export-ignore`,
			map[string]bool{"/escaped file": true},
		},
		"quoted path without a space before the attributes": {
			`"plain"export-ignore`,
			map[string]bool{"/plain": true},
		},
		"nothing below an excluded directory is re-included": {
			"docs export-ignore\ndocs/sub -export-ignore\ndocs/sub/keep.md !export-ignore\n*.md export-ignore\nREADME.md -export-ignore\n",
			map[string]bool{"/docs/sub/keep.md": true, "/docs/sub": true, "/src/README.md": false, "/src/other.md": true},
		},
		"macros expand in place": {
			"a dist-ignore\n[attr]dist-ignore export-ignore\n[attr]nested text dist-ignore\n[attr]keep -export-ignore\n[attr]loop loop export-ignore\nb nested\nc export-ignore keep\nd keep dist-ignore\ne export-ignore -dist-ignore\nf !nested\ng loop\n",
			map[string]bool{"/a": true, "/b": true, "/c": false, "/d": true, "/e": true, "/f": false, "/g": true},
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := uniqueTmpDirectory(t)
			if err := os.WriteFile(source+"/.gitattributes", []byte(c.attributes), 0o644); err != nil {
				t.Fatal(err)
			}

			filter, err := NewGitExcludeFilter(source)
			if err != nil {
				t.Fatal(err)
			}

			for path, want := range c.want {
				got, err := filter.Filter(path, false)
				if err != nil {
					t.Fatalf("%s: %v", path, err)
				}

				if got != want {
					t.Errorf("Filter(%q) = %v, want %v", path, got, want)
				}
			}
		})
	}
}
