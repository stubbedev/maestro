package opcache

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestProjectDefines(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, "stale")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	longAgo := time.Now().Add(-2 * maxAge)
	if err := os.Chtimes(stale, longAgo, longAgo); err != nil {
		t.Fatal(err)
	}

	defines := ProjectDefines(root)

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("root holds %v, want only the project's directory", entries)
	}
	dir := filepath.Join(root, entries[0].Name())
	if want := []string{"opcache.file_cache=" + dir, "opcache.file_cache_only=1"}; !slices.Equal(defines, want) {
		t.Errorf("defines %q, want %q", defines, want)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("mode %v, want 0700", info.Mode().Perm())
	}
	if again := ProjectDefines(root); !slices.Equal(again, defines) {
		t.Errorf("the same project got %q, then %q", defines, again)
	}
}

func TestProjectDefines_None(t *testing.T) {
	cases := map[string]string{
		"no root":           "",
		"root under a file": filepath.Join(fileIn(t), "opcache"),
	}
	for name, root := range cases {
		t.Run(name, func(t *testing.T) {
			if defines := ProjectDefines(root); defines != nil {
				t.Errorf("defines %q, want none", defines)
			}
		})
	}
}

func fileIn(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}
