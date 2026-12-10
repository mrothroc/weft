package plugin

import (
	"fmt"
	"maps"
)

// BundledPluginBinaryMissingError refuses execution that depends on a missing embed.
type BundledPluginBinaryMissingError struct {
	Plugin string
}

func (e *BundledPluginBinaryMissingError) Error() string {
	return fmt.Sprintf("%s: bundled plugin %q has no embedded runtime binary. Rebuild weft with make build.", e.ErrorCode(), e.Plugin)
}

func (*BundledPluginBinaryMissingError) ErrorCode() string {
	return "BUNDLED_PLUGIN_BINARY_MISSING"
}

// InsertTestMissingBundledRuntime inserts the metadata stub left by a skipped bundle.
func (pm *PluginManager) InsertTestMissingBundledRuntime(manifest *Manifest) {
	pm.InsertTestPlugin(manifest.Name, &ManagedPlugin{
		Discovered: DiscoveredPlugin{Manifest: manifest, Source: SourceEmbedded, missingBundledRuntime: manifest},
		State:      StateFailed,
	})
}

// RequireBundledRuntime checks the components needed for an execution without
// publishing ownership or activating a plugin.
func (pm *PluginManager) RequireBundledRuntime(components ...string) error {
	if pm == nil {
		return nil
	}
	pm.mu.Lock()
	defer pm.mu.Unlock()

	var candidates map[string]*ManagedPlugin
	for name, loaded := range pm.plugins {
		if loaded == nil || loaded.Discovered.missingBundledRuntime == nil {
			continue
		}
		if candidates == nil {
			candidates = maps.Clone(pm.plugins)
		}
		candidates[name] = &ManagedPlugin{
			Discovered: DiscoveredPlugin{Manifest: loaded.Discovered.missingBundledRuntime, Source: SourceBundled},
			State:      StateLoaded,
		}
	}
	if candidates == nil {
		return nil
	}
	winners := rankedOwnershipForComponents(candidates, components, false)
	for _, selected := range pm.componentBindingsLocked(components...) {
		winner := winners[selected.Component]
		if winner != "" && pm.plugins[winner].Discovered.missingBundledRuntime != nil && !selected.active {
			return &BundledPluginBinaryMissingError{Plugin: winner}
		}
	}
	return nil
}
