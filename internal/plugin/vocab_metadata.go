package plugin

import (
	"path"

	"wefthq.dev/weft/internal/plugin/bundled"
)

// ActivePluginVocabulary returns the PluginVocabularyMetadata from the first
// active plugin that declares it, or nil when no active plugin has metadata.
// Callers MUST treat the returned value as read-only.
func (pm *PluginManager) ActivePluginVocabulary() *PluginVocabularyMetadata {
	if pm == nil {
		return nil
	}
	for _, mp := range pm.ActivePlugins() {
		if mp == nil || mp.Discovered.Manifest == nil || mp.Discovered.Manifest.Bundle == nil {
			continue
		}
		if meta := mp.Discovered.Manifest.Bundle.Metadata; meta != nil {
			return meta
		}
	}
	return nil
}

// BundledPluginVocabulary reads metadata from bundled plugin manifests embedded
// in the binary. It returns the first metadata block found across all bundled
// plugins. This is called before the plugin subprocess starts (e.g. in
// degraded-mode startup) to seed tool catalogs from the manifest's declared
// vocabulary without requiring the plugin to be running.
func BundledPluginVocabulary() *PluginVocabularyMetadata {
	entries, _, err := bundled.Inventory()
	if err != nil {
		return nil
	}

	// Collect unique plugin directory names from the inventory entries.
	seen := make(map[string]bool)
	for _, entry := range entries {
		// Entry paths are "staged/<plugindir>/...", extract the plugindir.
		if len(entry.Path) < len("staged/") {
			continue
		}
		rest := entry.Path[len("staged/"):]
		// rest is "<plugindir>/..." — extract just the directory component.
		for i, c := range rest {
			if c == '/' {
				seen[rest[:i]] = true
				break
			}
		}
	}

	for pluginDir := range seen {
		manifestBytes, err := bundled.FS.ReadFile(path.Join("staged", pluginDir, "plugin.yaml"))
		if err != nil {
			continue
		}
		manifest, err := ParseManifest(manifestBytes)
		if err != nil {
			continue
		}
		if manifest.Bundle != nil && manifest.Bundle.Metadata != nil {
			return manifest.Bundle.Metadata
		}
	}
	return nil
}
