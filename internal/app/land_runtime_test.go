package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/plugin"
)

func TestLandRuntimeRefusesWithoutStorageSettlement(t *testing.T) {
	for _, tc := range []struct {
		name        string
		storage     bool
		storageDecl bool
		losingDecl  bool
	}{
		{name: "gates only"},
		{name: "active storage lacks capability", storage: true},
		{name: "losing storage declares capability", storage: true, losingDecl: true},
		{name: "active storage declares capability", storage: true, storageDecl: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := plugin.NewPluginManager()
			t.Cleanup(func() { _ = pm.Close() })
			gates := insertLandOwner(t, pm, "gates-fixture", "gates", plugin.SourceInstalled, true)
			var storage *characterizationAppTransport
			if tc.storage {
				storage = insertLandOwner(t, pm, "storage-fixture", "storage", plugin.SourceInstalled, tc.storageDecl)
			}
			if tc.losingDecl {
				insertLandOwner(t, pm, "losing-storage", "storage", plugin.SourceBundled, true)
			}
			if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
				t.Fatal(err)
			}
			reg := capability.New()
			if err := registerManifestCapabilitiesByOwnership(pm, reg); err != nil {
				t.Fatal(err)
			}
			binding, id, err := landStorageBinding(plugin.NewComponentRouter(pm), reg)
			if tc.storageDecl {
				if err != nil || id == "" || binding.Owner != "storage-fixture" {
					t.Fatalf("storage binding=%+v identity=%q error=%v", binding, id, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "storage") ||
				!strings.Contains(err.Error(), wire.LandSettlementCapability) || (tc.storage && !strings.Contains(err.Error(), "storage-fixture")) {
				t.Fatalf("want named storage capability refusal, got %v", err)
			}
			if len(gates.calls) != 0 || storage != nil && len(storage.calls) != 0 {
				t.Fatal("storage capability selection called a provider")
			}
		})
	}
}

func TestLandStorageBindingChangeRequiresRestart(t *testing.T) {
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	old := insertLandOwner(t, pm, "storage-before", "storage", plugin.SourceBundled, true)
	gates := insertLandOwner(t, pm, "gates-fixture", "gates", plugin.SourceBundled, false)
	cfg := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(cfg); err != nil {
		t.Fatal(err)
	}
	bindings := pm.ComponentBindings("storage", "gates")
	latch := &daemonBindingLatch{manager: pm, bindings: bindings}
	router := plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(pm), bindings, latch.check)
	unwatch := pm.OnOwnershipChange(func(_ []plugin.OwnershipChange) { _ = latch.check("land") })
	defer unwatch()
	if _, err := router.RouteComponent(t.Context(), "storage", &plugin.Request{Method: "ping"}); err != nil {
		t.Fatal(err)
	}
	next := insertLandOwner(t, pm, "storage-after", "storage", plugin.SourceInstalled, true)
	if _, err := pm.Reconcile(cfg); err != nil {
		t.Fatal(err)
	}
	client := landqueue.SettlementClient{Router: router}
	_, failure := client.Settle(t.Context(), landqueue.Item{}, landqueue.Admission{}, landqueue.Entry{
		Prepare: &wire.GitLandPrepareResponse{}, Receipt: &wire.GitLandApplyResponse{},
	})
	first := latch.check("settle")
	if !plugin.IsDaemonRestartRequired(first) || first != latch.check("resume") || failure == nil ||
		failure.Reason != landqueue.ProviderUnavailable || !strings.Contains(failure.Detail, "storage-after") ||
		!strings.Contains(failure.NextStep, "restart") {
		t.Fatalf("restart latch=%v settlement failure=%+v", first, failure)
	}
	if len(old.calls) != 1 || len(next.calls) != 0 || len(gates.calls) != 0 {
		t.Fatalf("unexpected provider calls: old=%v new=%v gates=%v", old.calls, next.calls, gates.calls)
	}
}

func insertLandOwner(t *testing.T, pm *plugin.PluginManager, name, component, source string, declare bool) *characterizationAppTransport {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, name)
	if err := os.WriteFile(binary, []byte(name), 0o700); err != nil {
		t.Fatal(err)
	}
	decl := &plugin.Component{Enabled: true}
	if declare {
		decl.Capabilities = []plugin.CapabilityDecl{{Name: wire.LandSettlementCapability, Trust: "local"}}
	}
	tr := &characterizationAppTransport{tag: name}
	pm.InsertTestPlugin(name, &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Dir: dir, Source: source, Manifest: &plugin.Manifest{
			Name: name, Version: "1", Transport: "stdio", Binary: binary,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{component: decl}),
		}},
		State: plugin.StateActive, Transport: tr, ActiveComps: map[string]bool{component: true},
	})
	return tr
}

func TestLandGitBindingChangeRequiresRestart(t *testing.T) {
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	characterizationInsertAppPlugin(pm, "daemon-fixture", plugin.SourceBundled,
		&characterizationAppTransport{tag: "daemon-fixture"}, "daemon")
	characterizationInsertAppPlugin(pm, "git-before", plugin.SourceBundled,
		&characterizationAppTransport{tag: "git-before"}, wire.ComponentGitHost)
	config := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(config); err != nil {
		t.Fatal(err)
	}
	router := plugin.NewComponentRouter(pm)
	daemon, err := ResolveDaemonRouting(router)
	if err != nil {
		t.Fatal(err)
	}
	land := &daemonBindingLatch{manager: pm, bindings: pm.ComponentBindings(wire.ComponentGitHost)}
	if err = land.check("land"); err != nil {
		t.Fatal(err)
	}
	unwatch := pm.OnOwnershipChange(func(_ []plugin.OwnershipChange) { _ = land.check("land") })
	defer unwatch()
	characterizationInsertAppPlugin(pm, "git-after", plugin.SourceInstalled,
		&characterizationAppTransport{tag: "git-after"}, wire.ComponentGitHost)
	if _, err = pm.Reconcile(config); err != nil {
		t.Fatal(err)
	}
	first := land.check("apply")
	if !plugin.IsDaemonRestartRequired(first) || land.check("prepare") != first {
		t.Fatalf("land restart latch did not hold: %v", first)
	}
	if err = daemon.ValidateBindings("daemon"); err != nil {
		t.Fatalf("Git-only change affected daemon routing: %v", err)
	}
}
