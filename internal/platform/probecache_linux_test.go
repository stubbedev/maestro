package platform

import (
	"path/filepath"
	"testing"
)

// storeMapped stores the probe of a php that mapped its binary, a library
// and the extra mappings, and returns whether the entry is used.
func storeMapped(t *testing.T, extra ...string) bool {
	t.Helper()
	t.Setenv("MAESTRO_CACHE_DIR", t.TempDir())

	dir := t.TempDir()
	binary := filepath.Join(dir, "php")
	lib := filepath.Join(dir, "libphp.so")
	writeFile(t, binary, "\x7fELF php")
	writeFile(t, lib, "library")

	key := probeCacheKey(binary)
	output := fakeProbeOutput(t, "8.5.1", append([]string{binary, lib}, extra...)...)

	s, err := ParseSnapshot(binary, output)
	if err != nil {
		t.Fatal(err)
	}

	storeProbeCache(key, binary, s, output, trustedStart())

	return loadProbeCache(key, binary) != nil
}

// A php mapping anonymous shared memory (opcache's, always loaded from
// php 8.5 on) is cached, its memory not taken for a file.
func TestProbeCache_AnonymousSharedMemory(t *testing.T) {
	if !storeMapped(t, anonymousSharedMapping) {
		t.Fatal("the probe of a php mapping anonymous shared memory was not cached")
	}
}

// A php mapping a file removed or replaced while it ran is not cached.
func TestProbeCache_DeletedFileMapped(t *testing.T) {
	for _, mapped := range []string{"/usr/lib/libgone.so (deleted)", "/dev/shm/segment (deleted)"} {
		if storeMapped(t, mapped) {
			t.Errorf("the probe of a php mapping %q was cached", mapped)
		}
	}
}
