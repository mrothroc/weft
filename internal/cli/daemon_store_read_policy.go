package cli

import (
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
)

// daemonSelectedStore selects inputs only; legitimacy belongs to storepaths.
func daemonSelectedStore(pm *plugin.PluginManager, root string) (string, bool) {
	bindings := pm.ComponentBindings("daemon")
	if len(bindings) == 0 {
		return "", false
	}
	owner, ok := pm.GetPlugin(bindings[0].Owner)
	if !ok || owner.Discovered.Manifest == nil || !owner.Discovered.Manifest.ConsumesLocalStore {
		return "", false
	}
	if explicitDBSelection() {
		return dbPath(), true
	}
	return storepaths.ForProjectStore("", root).ProjectDB(), true
}
