package app

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

// TestApp_OnToolsChanged_FiresOnOwnershipFlip is a unit
// test for the App-side half of the hot-reload chain. The full end-to-end
// chain is:
//
//	a plugin reload / ownership change
//	  → PluginManager.Reconcile (substrate)
//	    → OwnershipChange listener
//	      → App.refreshPluginTools
//	        → App.OnToolsChanged listeners
//	          → MCP server.SetTools
//	            → notifications/tools/list_changed (per MCP spec)
//
// This test exercises the substrate -> App.refreshPluginTools ->
// OnToolsChanged hop. The mcp.runMCPServer side is exercised by the
// existing TestRunWithCapabilities_RegistersTools (capability path) plus
// the equivalent ownership-aware code path which calls SetTools the same
// way go-mcp does for capability change.
//
// Locking the contract here means a future change that drops App's
// OnToolsChanged subscription on the OwnershipChange stream — or
// silently breaks refreshPluginTools — fails CI with a clear diagnostic
// that points back at app.go.
func TestApp_OnToolsChanged_FiresOnOwnershipFlip(t *testing.T) {
	a := newToolsListenerApp(t)
	var fires int32
	unsub := a.OnToolsChanged(func() {
		atomic.AddInt32(&fires, 1)
	})
	defer unsub()

	pm := a.PluginManager()
	if pm == nil {
		t.Fatal("PluginManager is nil — fixture setup broke")
	}

	// Trigger a reconcile that flips ownership from local mode to a
	// distinct mode where a different plugin wins. This invokes the
	// listener wired in app.New.
	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Listeners are called synchronously after the reconcile pass, but
	// allow a brief grace window in case future implementations dispatch
	// to a goroutine. Fail-loud after 1 second.
	deadline := time.Now().Add(1 * time.Second)
	for atomic.LoadInt32(&fires) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if atomic.LoadInt32(&fires) == 0 {
		t.Fatal("OnToolsChanged listener was not invoked after Reconcile flipped ownership — hot-reload chain is broken")
	}
}

// TestApp_OnToolsChanged_NoOpReconcileDoesNotFire verifies the inverse: a
// reconcile that does not change ownership must not fire the listener. The
// substrate suppresses notifyOwnershipListeners when the diff is empty;
// this test catches a regression that would spam the MCP client with
// spurious notifications/tools/list_changed events.
func TestApp_OnToolsChanged_NoOpReconcileDoesNotFire(t *testing.T) {
	a := newToolsListenerApp(t)
	var fires int32
	unsub := a.OnToolsChanged(func() {
		atomic.AddInt32(&fires, 1)
	})
	defer unsub()

	pm := a.PluginManager()
	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	// First reconcile establishes ownership.
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	// Reset counter so we observe only the second reconcile.
	atomic.StoreInt32(&fires, 0)

	// Second reconcile with the same snapshot — desired ownership equals
	// current ownership, so the diff is empty.
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}

	// Allow time for an erroneous async fire.
	time.Sleep(50 * time.Millisecond)
	if got := atomic.LoadInt32(&fires); got != 0 {
		t.Errorf("OnToolsChanged fired %d times for a no-op reconcile — should be 0", got)
	}
}

// TestApp_OnToolsChanged_UnsubStopsCallbacks verifies that the
// unsubscribe func returned by OnToolsChanged actually disables the
// callback so no further refresh notifications reach the listener.
func TestApp_OnToolsChanged_UnsubStopsCallbacks(t *testing.T) {
	a := newToolsListenerApp(t)
	var fires int32
	unsub := a.OnToolsChanged(func() {
		atomic.AddInt32(&fires, 1)
	})
	unsub()

	pm := a.PluginManager()
	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	time.Sleep(50 * time.Millisecond)
	if got := atomic.LoadInt32(&fires); got != 0 {
		t.Errorf("OnToolsChanged listener fired %d times after Unsubscribe — should be 0", got)
	}
}

func TestApp_OnToolsChanged_UnsubscribeRemovesEntry(t *testing.T) {
	a := newToolsListenerApp(t)

	const k = 10
	unsubs := make([]func(), 0, k)
	for i := 0; i < k; i++ {
		unsubs = append(unsubs, a.OnToolsChanged(func() {}))
	}
	for _, unsub := range unsubs {
		unsub()
		unsub()
	}

	a.toolsMu.RLock()
	got := len(a.toolsListeners)
	a.toolsMu.RUnlock()
	if got != 0 {
		t.Fatalf("toolsListeners length after unsubscribe = %d, want 0", got)
	}

	var fires int32
	unsub := a.OnToolsChanged(func() {
		atomic.AddInt32(&fires, 1)
	})
	defer unsub()

	pm := a.PluginManager()
	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	deadline := time.Now().Add(1 * time.Second)
	for atomic.LoadInt32(&fires) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if atomic.LoadInt32(&fires) == 0 {
		t.Fatal("fresh OnToolsChanged listener was not invoked after unsubscribe churn")
	}
}

// newToolsListenerApp builds a minimal App via app.New() with disk-installed
// cloud plugins disabled (hermeticity) and the embedded weft-local plugin
// loaded normally. The App.New constructor wires the OnOwnershipChange
// subscription that calls App.refreshPluginTools — which is what
// these tests verify.
func newToolsListenerApp(t *testing.T) *App {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := tmpDir + "/tools_refresh.db"
	resolved := &config.ResolvedConfig{
		Config:      &config.Config{PluginsDisabled: hermeticDiskPlugins},
		Scope:       config.ScopeUser,
		ProjectRoot: tmpDir,
	}
	a, err := New(dbPath, tmpDir, resolved, nil, "", "", testCapReg())
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })

	// Insert a second plugin via PluginManager so the next Reconcile has
	// a real flip to perform — without a competing manifest the diff
	// would be empty and the listener wouldn't be exercised.
	a.pluginManager.InsertTestPlugin("v7-p4-phase7-cloud-stub", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{
				Name: "v7-p4-phase7-cloud-stub",
				Components: plugin.NewComponentMap(map[string]*plugin.Component{
					"review": &plugin.Component{
						HandlesGateTypes: []string{"fixture_check"},
						Enabled:          true,
						ActivateWhen:     map[string]interface{}{"mode": "cloud"},
					},
				}),
			},
			Source: plugin.SourceUser,
		},
		Transport:   stubTransportOwnership{},
		State:       plugin.StateLoaded,
		ActiveComps: make(map[string]bool),
	})
	return a
}

// stubTransportOwnership is a no-op transport for plugins inserted into
// tests via InsertTestPlugin. We never invoke Send; the test only needs
// PluginManager.Reconcile to count the plugin as a candidate.
type stubTransportOwnership struct{}

func (stubTransportOwnership) Send(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	return nil, nil
}
func (stubTransportOwnership) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (stubTransportOwnership) Close() error { return nil }

// TestApp_OnToolsChanged_ConcurrentSubscribers verifies that multiple
// listeners observe the same flip. The MCP server is one subscriber; future
// callers (CLI watchers, embeddings) might add more.
func TestApp_OnToolsChanged_ConcurrentSubscribers(t *testing.T) {
	a := newToolsListenerApp(t)

	var fires int32
	const N = 5
	unsubs := make([]func(), N)
	var wg sync.WaitGroup
	for i := 0; i < N; i++ {
		wg.Add(1)
		idx := i
		unsubs[idx] = a.OnToolsChanged(func() {
			atomic.AddInt32(&fires, 1)
			wg.Done()
		})
	}

	pm := a.PluginManager()
	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("only %d/%d listeners fired within 2s", atomic.LoadInt32(&fires), N)
	}

	if got := int(atomic.LoadInt32(&fires)); got != N {
		t.Errorf("OnToolsChanged fires = %d, want %d", got, N)
	}
	for _, unsub := range unsubs {
		unsub()
	}
}
