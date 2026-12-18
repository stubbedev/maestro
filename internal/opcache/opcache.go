// Package opcache ports nothing: it keeps what the php processes maestro
// starts compile (scripts' and the plugin runtime's) between runs, in an
// opcache file cache per project (deliberate deviation 12 in
// docs/PORTING.md).
package opcache

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"time"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util/fsstate"
)

const (
	maxProjects = 8
	maxAge      = 30 * 24 * time.Hour
)

// ProjectDefines returns the -d defines giving a php started in the
// working directory its project's file cache under root, which they
// renew, pruning root to the projects used last. The php must be one
// platform.Snapshot.OpcacheFileCacheSafe accepts. There are none without
// a root, or when the directory cannot be made.
func ProjectDefines(root string) []string {
	if root == "" {
		return nil
	}

	cwd, err := php.Getcwd()
	if err != nil {
		return nil
	}

	key := fsstate.NewKeyHash()
	key.String(cwd)
	dir := filepath.Join(root, hex.EncodeToString(key.Sum(nil)))

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil {
		return nil
	}
	fsstate.PruneDirs(root, maxProjects, maxAge)

	return []string{"opcache.file_cache=" + dir, "opcache.file_cache_only=1"}
}
