// Ports nothing: the opcache file cache maestro gives the php processes
// scripts start (deliberate deviation 12 in docs/PORTING.md).

package eventdispatcher

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"time"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util/fsstate"
)

const (
	scriptOpcacheMaxProjects = 8
	scriptOpcacheMaxAge      = 30 * 24 * time.Hour
)

// SetScriptOpcacheRoot sets the directory under which the php processes
// scripts start keep their compiled scripts between runs, one directory
// per project; "" (the default) gives them none.
func (d *EventDispatcher) SetScriptOpcacheRoot(root string) { d.scriptOpcacheRoot = root }

// scriptOpcacheDir is the opcache.file_cache of the php processes scripts
// start in the current project, renewed as used and with the root pruned
// to the projects used last; ok is false when they get none.
func (d *EventDispatcher) scriptOpcacheDir() (dir string, ok bool) {
	if d.scriptOpcacheRoot == "" || !d.php.OpcacheFileCacheSafe() {
		return "", false
	}

	cwd, err := php.Getcwd()
	if err != nil {
		return "", false
	}

	key := fsstate.NewKeyHash()
	key.String(cwd)
	dir = filepath.Join(d.scriptOpcacheRoot, hex.EncodeToString(key.Sum(nil)))

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false
	}
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil {
		return "", false
	}
	fsstate.PruneDirs(d.scriptOpcacheRoot, scriptOpcacheMaxProjects, scriptOpcacheMaxAge)

	return dir, true
}
