package eventdispatcher

import "github.com/stubbedev/maestro/internal/opcache"

// SetScriptOpcacheRoot sets the directory under which the php processes
// scripts start keep what they compile between runs (opcache.ProjectDefines);
// "" (the default) gives them none.
func (d *EventDispatcher) SetScriptOpcacheRoot(root string) { d.scriptOpcacheRoot = root }

func (d *EventDispatcher) scriptOpcacheDefines() []string {
	if !d.php.OpcacheFileCacheSafe() {
		return nil
	}

	return opcache.ProjectDefines(d.scriptOpcacheRoot)
}
