package plugin

import (
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/config"
)

// TestActivateFromConfig_SkipsSupersededOwner characterizes the activation
// ordering the release-review MEDIUM flagged: ActivateFromConfig runs AFTER
// ownership is resolved (app boot: bootStdioPlugins' Reconcile; workspace CLI:
// resolveWorkspacePlugins). A stale config entry naming a SUPERSEDED provider
// must not resurrect it.
//
// Setup: two plugins declare "storage"; the SourceUser plugin outranks the
// SourceBundled one, so Reconcile makes "winner" the sole owner and leaves
// "loser" inactive. Config then (staleley) requests "storage" on BOTH. Without
// the ownership guard in ActivateFromConfig, the loser would be re-activated —
// spawning its transport and opening its backing store, defeating the "never
// spawn a superseded provider" boot guarantee. The guard skips any component
// already owned by a different plugin, so the loser stays inactive and the
// single-owner invariant holds.
func TestActivateFromConfig_SkipsSupersededOwner(t *testing.T) {
	pm := NewPluginManager()
	storage := &Component{Enabled: true}
	pm.plugins["winner"] = reconcileTestPlugin("winner", SourceUser, map[string]*Component{"storage": storage})
	pm.plugins["loser"] = reconcileTestPlugin("loser", SourceBundled, map[string]*Component{"storage": storage})

	snapshot := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if owner, _ := pm.OwnerForComponent("storage"); owner != "winner" {
		t.Fatalf("after Reconcile, owner=%q, want winner", owner)
	}
	if loser, _ := pm.GetPlugin("loser"); loser.ActiveComps["storage"] {
		t.Fatalf("precondition: loser must be inactive for storage after Reconcile")
	}

	// Stale config names the superseded loser (and the winner) for storage.
	pm.ActivateFromConfig(map[string]config.PluginConfig{
		"loser":  {"storage": true},
		"winner": {"storage": true},
	})

	loser, _ := pm.GetPlugin("loser")
	if loser.ActiveComps["storage"] {
		t.Errorf("loser was re-activated for storage by ActivateFromConfig (superseded provider resurrected)")
	}
	if loser.State == StateActive {
		t.Errorf("loser state = StateActive, want it left inactive (StateLoaded)")
	}
	if owner, _ := pm.OwnerForComponent("storage"); owner != "winner" {
		t.Errorf("owner changed to %q, want winner unchanged", owner)
	}
	if owners := pm.ActiveOwnersForComponent("storage"); len(owners) != 1 || owners[0] != "winner" {
		t.Errorf("ActiveOwnersForComponent(storage) = %v, want [winner] (single-owner invariant)", owners)
	}
}

// TestReconcile_ConvergesSupersededActiveComp proves the backstop invariant
// that BOTH call sites rely on: a Reconcile runs after every ActivateFromConfig
// (app boot: activateByManifest; workspace CLI: resolveWorkspacePlugins), and
// Reconcile converges ActiveComps to the ownership map — deactivating any loser
// that became active through an ownership-blind path. This is why the activation
// ordering is safe even if some other path activates a superseded component
// directly.
func TestReconcile_ConvergesSupersededActiveComp(t *testing.T) {
	pm := NewPluginManager()
	storage := &Component{Enabled: true}
	pm.plugins["winner"] = reconcileTestPlugin("winner", SourceUser, map[string]*Component{"storage": storage})
	pm.plugins["loser"] = reconcileTestPlugin("loser", SourceBundled, map[string]*Component{"storage": storage})

	snapshot := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Simulate an ownership-blind activation of the superseded loser slipping
	// through (any path that flips ActiveComps without consulting ownership).
	if err := pm.Activate("loser", []string{"storage"}); err != nil {
		t.Fatalf("Activate loser: %v", err)
	}
	if loser, _ := pm.GetPlugin("loser"); !loser.ActiveComps["storage"] {
		t.Fatalf("precondition: loser must be active after direct Activate")
	}

	// The trailing Reconcile that both call sites always run must heal it.
	if _, err := pm.Reconcile(snapshot); err != nil {
		t.Fatalf("Reconcile #2: %v", err)
	}
	loser, _ := pm.GetPlugin("loser")
	if loser.ActiveComps["storage"] {
		t.Errorf("loser still active for storage after trailing Reconcile (not converged)")
	}
	if loser.State != StateLoaded {
		t.Errorf("loser state = %v, want StateLoaded after convergence", loser.State)
	}
	if owner, _ := pm.OwnerForComponent("storage"); owner != "winner" {
		t.Errorf("owner = %q, want winner", owner)
	}
	if owners := pm.ActiveOwnersForComponent("storage"); len(owners) != 1 || owners[0] != "winner" {
		t.Errorf("ActiveOwnersForComponent(storage) = %v, want [winner]", owners)
	}
}
