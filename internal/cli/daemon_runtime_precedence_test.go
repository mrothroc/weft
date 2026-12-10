package cli

import (
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// TestLoadDaemonSchedulerPlugins_ReconcilePopulatesOwnership proves that
// loadDaemonSchedulerPlugins resolves the "daemon" component owner through
// PluginManager.Reconcile, which publishes the authoritative ownership map.
// Before the release-8841 precedence cleanup this path used
// PreferredLoadedPluginForComponent + a manual Activate, which activated the
// provider but left pm.ownership empty — forcing the ComponentRouter onto its
// legacy source-rank fallback scan instead of the authoritative map.
//
// The test drives the real bundled weft-local daemon provider (the same staged
// subprocess the daemon/app/e2e suites boot) and asserts the authoritative
// ownership map records it as the daemon owner. Source-precedence selection
// among multiple providers is covered at the manager seam in
// internal/plugin/manager_reconcile_test.go; this test pins that the CLI
// scheduler composition actually runs Reconcile so that map is populated.
func TestLoadDaemonSchedulerPlugins_ReconcilePopulatesOwnership(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := t.TempDir()

	pluginMgr, _, err := loadDaemonSchedulerPlugins(root, captureFixtureInputs().Inputs)
	if err != nil {
		t.Fatalf("loadDaemonSchedulerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = pluginMgr.Close() })

	owner, ok := pluginMgr.OwnerForComponent("daemon")
	if !ok {
		t.Fatal("OwnerForComponent(daemon) not recorded — loadDaemonSchedulerPlugins did not populate the authoritative ownership map via Reconcile")
	}
	if owner == "" {
		t.Fatal("OwnerForComponent(daemon) returned an empty owner")
	}

	// The recorded owner must be active so the scheduler/lifecycle backends can
	// route scheduler_* / task_* / work_session_* over the stdio protocol.
	mp, found := pluginMgr.GetPlugin(owner)
	if !found {
		t.Fatalf("daemon owner %q not loaded", owner)
	}
	if mp.State != plugin.StateActive || !mp.ActiveComps["daemon"] {
		t.Fatalf("daemon owner %q not active for daemon component: state=%v activeComps=%v", owner, mp.State, mp.ActiveComps)
	}
}
