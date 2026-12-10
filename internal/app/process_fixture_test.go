package app

import (
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/fixture"
)

func loadAppTestPatternPlugin(t *testing.T, pluginMgr *plugin.PluginManager, name string) {
	t.Helper()

	pluginMgr.LoadEmbeddedWithTransport(&plugin.Manifest{
		Name:      name,
		Version:   "0.1.0",
		Transport: "stdio",
		Binary:    name,
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"gates": {Enabled: true},
			"patterns": {
				Enabled: true,
				Config: map[string]any{
					"processes": []any{fixture.DeliveryProcessName},
				},
			},
		}),
	}, plugin.NewEmbeddedTransport())
}

func isolateAppProcessDiscovery(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
}
