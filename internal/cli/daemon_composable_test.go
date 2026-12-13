package cli

import (
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

func TestDaemonCapabilityConflictFatal(t *testing.T) {
	pm := plugin.NewPluginManager()
	m, err := plugin.ParseManifest([]byte("name: p\nversion: v1\ntransport: stdio\nbinary: bin/p\ncomponents:\n  daemon:\n    enabled: true\n    capabilities: [{name: x, trust: local, composable: true}]\n  other:\n    enabled: true\n    capabilities: [{name: x, trust: local}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: m, Source: plugin.SourceUser}, nil)
	if warning, fatal := reconcileDaemonPluginOwners(pm, coreplugin.ConfigSnapshot{}, "test"); fatal == nil || warning != nil {
		t.Fatalf("warning=%v fatal=%v", warning, fatal)
	}
	mp, _ := pm.GetPlugin("p")
	m.Components.Get("other").Capabilities[0].Name = "other"
	if _, fatal := reconcileDaemonPluginOwners(pm, coreplugin.ConfigSnapshot{}, "test"); fatal != nil {
		t.Fatal(fatal)
	}
	reg := capability.New()
	registerWorkerDaemonManifestCapabilities(mp, reg)
	if rows := reg.AllProviders(); len(rows) != 1 || rows[0].Name != "x" || !rows[0].Composable || rows[0].Component != "daemon" {
		t.Fatalf("worker subset %v", rows)
	}
}
