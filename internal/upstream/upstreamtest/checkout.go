// Package upstreamtest gives tests the sources of the Composer release
// maestro ports, which tools/upstream/ref-sync.sh checks out
// (docs/PORTING.md, "Reference sources").
package upstreamtest

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/stubbedev/maestro/internal/switches"
)

// Checkout is the path of .ref/composer under moduleRoot, the module root
// relative to the test's directory. Without a complete checkout the test
// skips, or fails when switches.RequireRef is on.
func Checkout(tb testing.TB, moduleRoot string) string {
	tb.Helper()

	dir := moduleRoot + "/.ref/composer"
	// Installing vendor/ is ref-sync's last step, and this file the
	// install's.
	_, err := os.Stat(dir + "/vendor/autoload.php")
	switch {
	case err == nil:
		return dir
	case !errors.Is(err, fs.ErrNotExist):
		tb.Fatalf("looking for Composer's sources: %v", err)
	case switches.On(switches.RequireRef):
		tb.Fatalf("%s is set and Composer's sources are missing; run ref-sync: %v", switches.RequireRef, err)
	default:
		tb.Skipf("Composer's sources are missing; run ref-sync: %v", err)
	}

	return ""
}
