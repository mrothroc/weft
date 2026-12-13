package app

import (
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

func TestCapabilityConflictBootAndReload(t *testing.T) {
	pm := plugin.NewPluginManager()
	cfg := coreplugin.ConfigSnapshot{}
	reg := capability.New()
	reg.Register(capability.Capability{Name: "direct"})
	for _, id := range []string{"a", "b"} {
		m, err := plugin.ParseManifest([]byte("name: " + id + "\nversion: v1\ntransport: stdio\nbinary: bin/p\ncomponents:\n  " + id + ":\n    enabled: true\n    capabilities: [{name: x, trust: local, composable: true}]\n"))
		if err != nil {
			t.Fatal(err)
		}
		pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: m, Source: plugin.SourceUser}, nil)
	}
	if err := activateByManifest(pm, cfg, reg); err != nil || !reg.Has("x") {
		t.Fatalf("activation: %v", err)
	}
	// Same owners, changed declarations. Exercise the reload callback before
	// an explicit activation can mask a missed withdrawal or recovery.
	var notifications int
	pm.OnOwnershipChange(func(changes []plugin.OwnershipChange) {
		if len(changes) != 0 {
			t.Fatalf("unexpected owner change %v", changes)
		}
		notifications++
		_ = registerManifestCapabilitiesByOwnership(pm, reg)
	})
	b, _ := pm.GetPlugin("b")
	decl := &b.Discovered.Manifest.Components.Get("b").Capabilities[0]
	saved := *decl
	*decl = plugin.CapabilityDecl{Name: "x", Trust: "local"}
	if _, err := bootStdioPlugins(pm, cfg); err == nil {
		t.Error("boot accepted mixed declarations")
	}
	if notifications != 1 || reg.Has("x") {
		t.Fatal("same-owner conflict left stale capabilities")
	}
	if err := activateByManifest(pm, cfg, reg); err == nil || reg.Has("x") || !reg.Has("direct") {
		t.Errorf("stale manifest after conflict: %v, %v", err, reg.All())
	}
	*decl = saved
	if _, err := pm.Reconcile(cfg); err != nil || notifications != 2 || !reg.Has("x") {
		t.Fatalf("republication after recovery: %v", err)
	}
	if err := activateByManifest(pm, cfg, reg); err != nil || !reg.Has("x") {
		t.Fatalf("failed to recover: %v", err)
	}
}
