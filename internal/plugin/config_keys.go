package plugin

import (
	"log/slog"

	"wefthq.dev/weft/internal/config"
)

// configKeySourceOrder is the precedence order (highest first) used to resolve a
// config-key name declared by more than one plugin. It mirrors the plugin source
// precedence used elsewhere (project > user > installed > embedded > bundled).
var configKeySourceOrder = []string{
	SourceProject,
	SourceUser,
	SourceInstalled,
	SourceEmbedded,
	SourceBundled,
}

// ConfigKeySpecs collects the plugin-contributed config-key declarations from
// discovered plugins into neutral config.PluginKeySpec values. Cross-plugin
// name collisions resolve by source precedence (highest wins; the loser is
// dropped with a one-time warning); a declaration colliding with a reserved
// host key is dropped defensively (manifest validation already rejects it at
// parse time). The result feeds config.NewKeySet so the CLI, MCP, and snapshot
// forwarder all agree on the accepted key set.
func ConfigKeySpecs(discovered []DiscoveredPlugin) []config.PluginKeySpec {
	seen := make(map[string]config.PluginKeySpec)
	for _, source := range configKeySourceOrder {
		for _, dp := range discovered {
			if dp.Source != source || dp.Manifest == nil {
				continue
			}
			for _, decl := range dp.Manifest.ConfigKeys {
				if decl.Name == "" || config.KnownKey(decl.Name) {
					continue
				}
				if _, ok := seen[decl.Name]; ok {
					slog.Warn("duplicate plugin config key declaration ignored (lower precedence)",
						"key", decl.Name, "plugin", dp.Manifest.Name, "source", dp.Source)
					continue
				}
				seen[decl.Name] = config.PluginKeySpec{
					Name: decl.Name,
					Type: config.PluginKeyType(decl.Type),
				}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]config.PluginKeySpec, 0, len(seen))
	for _, spec := range seen {
		out = append(out, spec)
	}
	return out
}
