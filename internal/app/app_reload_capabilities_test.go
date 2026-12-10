package app

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

// reloadCapabilityComponent is a neutral (non-SDLC) component name so the
// fixture exercises the generic ownership/registration path without pulling in
// the review-component gate-type requirement.
const reloadCapabilityComponent = "example"

// reloadCapabilityManifest builds a disk-discovered http manifest whose single
// "example" component is enabled and declares exactly the supplied capability
// names. ReloadPlugin re-discovers this file from disk, so the file content is
// the source of truth after every rewrite.
func reloadCapabilityManifest(name string, caps ...string) *plugin.Manifest {
	decls := make([]plugin.CapabilityDecl, 0, len(caps))
	for _, c := range caps {
		decls = append(decls, plugin.CapabilityDecl{Name: c, Category: "sample", Trust: "local"})
	}
	return &plugin.Manifest{
		Name:      name,
		Version:   "1.0.0",
		Transport: "http",
		Endpoint:  "https://no-request.invalid",
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			reloadCapabilityComponent: {Enabled: true, Capabilities: decls},
		}),
	}
}

func writeReloadCapabilityManifest(t *testing.T, dir string, m *plugin.Manifest) {
	t.Helper()
	raw, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// setupReloadCapabilityApp builds an App whose plugin manager owns a
// disk-discovered plugin declaring the baseline capabilities, with the
// capability registry seeded exactly the way boot does (Reconcile, then
// manifest capability registration).
func setupReloadCapabilityApp(t *testing.T, name string, baseline ...string) (*App, *capability.Registry, string) {
	t.Helper()
	characterizationAppIsolation(t)
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := reloadCapabilityManifest(name, baseline...)
	writeReloadCapabilityManifest(t, dir, manifest)

	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	pm.InsertTestPlugin(name, &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: manifest, Dir: dir, Source: plugin.SourceUser},
		State:       plugin.StateLoaded,
		ActiveComps: make(map[string]bool),
	})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	if owner, ok := pm.OwnerForComponent(reloadCapabilityComponent); !ok || owner != name {
		t.Fatalf("component %q not owned by %q (got %q, ok=%v)", reloadCapabilityComponent, name, owner, ok)
	}

	reg := capability.New()
	if err := registerManifestCapabilitiesByOwnership(pm, reg); err != nil {
		t.Fatal(err)
	}
	return &App{pluginManager: pm, capabilityRegistry: reg}, reg, dir
}

func capabilityNames(reg *capability.Registry) []string {
	out := make([]string, 0)
	for _, c := range reg.All() {
		out = append(out, c.Name)
	}
	return out
}

// toolsChangedRecorder captures the capability-registry probe result observed
// each time an OnToolsChanged listener fires. ReloadPlugin must register the
// reloaded manifest's capabilities BEFORE a.refreshPluginTools() fires those
// listeners, so every notification already sees the corrected registry.
type toolsChangedRecorder struct {
	calls  int
	seenOK []bool
}

// recordRegistryAtToolChange registers an OnToolsChanged listener on host that
// records whether correct() holds at the instant each notification fires.
func recordRegistryAtToolChange(host *App, correct func() bool) *toolsChangedRecorder {
	rec := &toolsChangedRecorder{}
	host.OnToolsChanged(func() {
		rec.calls++
		rec.seenOK = append(rec.seenOK, correct())
	})
	return rec
}

// requireSawCorrectRegistry fails unless the listener fired at least once
// during the reload and the registry already reflected the reloaded manifest on
// every notification. situation names the expected post-reload state for the
// failure message.
func (r *toolsChangedRecorder) requireSawCorrectRegistry(t *testing.T, reg *capability.Registry, situation string) {
	t.Helper()
	if r.calls == 0 {
		t.Fatalf("OnToolsChanged listener never fired during reload (%s); registry=%v", situation, capabilityNames(reg))
	}
	for i, ok := range r.seenOK {
		if !ok {
			t.Fatalf("OnToolsChanged notification %d/%d fired while the capability registry was still stale (%s); final registry=%v",
				i+1, r.calls, situation, capabilityNames(reg))
		}
	}
}

// TestReloadPluginRefreshesManifestCapabilities pins the contract that a
// plugin reload re-reads manifest-declared capabilities, not just the tool
// catalog: a manifest that GAINS a capability registers it, a manifest that
// LOSES a capability drops it, and an unchanged manifest is a positive
// control (so a "replace the whole namespace" implementation cannot pass by
// simply clearing everything).
func TestReloadPluginRefreshesManifestCapabilities(t *testing.T) {
	const name = "cap-reload"

	t.Run("gains a capability", func(t *testing.T) {
		host, reg, dir := setupReloadCapabilityApp(t, name, "sample:alpha")
		if !reg.Has("sample:alpha") || reg.Has("sample:beta") {
			t.Fatalf("baseline registry = %v", capabilityNames(reg))
		}
		rec := recordRegistryAtToolChange(host, func() bool {
			return reg.Has("sample:alpha") && reg.Has("sample:beta")
		})
		writeReloadCapabilityManifest(t, dir, reloadCapabilityManifest(name, "sample:alpha", "sample:beta"))
		if _, err := host.ReloadPlugin(name); err != nil {
			t.Fatal(err)
		}
		rec.requireSawCorrectRegistry(t, reg, "gained sample:beta")
		if !reg.Has("sample:beta") {
			t.Fatalf("reload did not register gained capability; registry=%v", capabilityNames(reg))
		}
		if !reg.Has("sample:alpha") {
			t.Fatalf("reload dropped retained capability; registry=%v", capabilityNames(reg))
		}
	})

	t.Run("loses a capability", func(t *testing.T) {
		host, reg, dir := setupReloadCapabilityApp(t, name, "sample:alpha", "sample:beta")
		if !reg.Has("sample:alpha") || !reg.Has("sample:beta") {
			t.Fatalf("baseline registry = %v", capabilityNames(reg))
		}
		rec := recordRegistryAtToolChange(host, func() bool {
			return reg.Has("sample:alpha") && !reg.Has("sample:beta")
		})
		writeReloadCapabilityManifest(t, dir, reloadCapabilityManifest(name, "sample:alpha"))
		if _, err := host.ReloadPlugin(name); err != nil {
			t.Fatal(err)
		}
		rec.requireSawCorrectRegistry(t, reg, "lost sample:beta")
		if reg.Has("sample:beta") {
			t.Fatalf("reload kept removed capability; registry=%v", capabilityNames(reg))
		}
		if !reg.Has("sample:alpha") {
			t.Fatalf("reload dropped retained capability; registry=%v", capabilityNames(reg))
		}
	})

	t.Run("unchanged manifest is a positive control", func(t *testing.T) {
		host, reg, dir := setupReloadCapabilityApp(t, name, "sample:alpha")
		writeReloadCapabilityManifest(t, dir, reloadCapabilityManifest(name, "sample:alpha"))
		if _, err := host.ReloadPlugin(name); err != nil {
			t.Fatal(err)
		}
		if !reg.Has("sample:alpha") {
			t.Fatalf("unchanged reload lost capability; registry=%v", capabilityNames(reg))
		}
	})
}

func TestReloadPreservesReconciledPublication(t *testing.T) {
	const name = "cap-reload-with-bundle"
	host, _, dir := setupReloadCapabilityApp(t, name, "sample:alpha")
	manifest := reloadCapabilityManifest(name, "sample:beta")
	manifest.Components.Set("direct", &plugin.Component{Enabled: true, ProtocolOnly: true})
	manifest.Bundle = toolBundle("sample-tool")
	writeReloadCapabilityManifest(t, dir, manifest)
	if _, err := host.ReloadPlugin(name); err != nil {
		t.Fatal(err)
	}
	for _, tool := range SelectActiveBundleTools(host.pluginManager) {
		if tool.OwnerPlugin == name && tool.Name == "sample-tool" {
			return
		}
	}
	t.Fatal("reload left publication gated despite reconciled ordinary ownership")
}
