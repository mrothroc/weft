package cli

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// workerBackendCloseRecorder is a routeFn seam: it records the method and params
// Close routes, and can be made to fail, so the best-effort contract is
// observable without a live plugin.
type workerBackendCloseRecorder struct {
	methods []string
	params  []any
	err     error
}

func (r *workerBackendCloseRecorder) route(_ context.Context, method string, params any, _ any) error {
	r.methods = append(r.methods, method)
	r.params = append(r.params, params)
	return r.err
}

// TestPluginWorkerBackend_CloseDeregistersOnCleanShutdown asserts the clean
// shutdown path tells the daemon plugin this worker is gone. Without it, a
// worker that drained and exited leaves a fresh pulse behind, and a redispatch
// inside the 10m staleness window is ACCEPTED with nothing left to drain the
// task queue.
func TestPluginWorkerBackend_CloseDeregistersOnCleanShutdown(t *testing.T) {
	rec := &workerBackendCloseRecorder{}
	b := &pluginWorkerBackend{routeFn: rec.route}

	if err := b.Close(); err != nil {
		t.Fatalf("Close = %v, want nil", err)
	}
	if len(rec.methods) != 1 || rec.methods[0] != daemonproto.MethodWorkerDeregister {
		t.Fatalf("Close routed methods = %v, want exactly [%s]", rec.methods, daemonproto.MethodWorkerDeregister)
	}
	// worker_deregister carries no params: the plugin knows which worker it is
	// registered as, and Close has no identity to add.
	if rec.params[0] != nil {
		t.Errorf("Close params = %#v, want nil", rec.params[0])
	}
}

// TestPluginWorkerBackend_CloseIsBestEffort asserts a deregister failure does NOT
// fail shutdown: the pulse is bookkeeping, and a worker that cannot tell the
// plugin it is leaving must still exit cleanly. The 10m staleness threshold is
// the backstop for exactly this case (as it is for a crash).
func TestPluginWorkerBackend_CloseIsBestEffort(t *testing.T) {
	rec := &workerBackendCloseRecorder{err: errors.New("transport down")}
	b := &pluginWorkerBackend{routeFn: rec.route}

	if err := b.Close(); err != nil {
		t.Fatalf("Close after a deregister failure = %v, want nil (shutdown must not fail over bookkeeping)", err)
	}
	if len(rec.methods) != 1 {
		t.Fatalf("Close routed %v, want one attempt", rec.methods)
	}
}

// TestPluginWorkerBackend_CloseIsIdempotent asserts a repeated Close is safe:
// core/worker calls it once today, but a double-close must not panic or change
// the either-or contract. A second, redundant delete is harmless on the plugin
// side, where deregister is a keyed no-op when the row is already gone.
func TestPluginWorkerBackend_CloseIsIdempotent(t *testing.T) {
	rec := &workerBackendCloseRecorder{}
	b := &pluginWorkerBackend{routeFn: rec.route}

	for i := 0; i < 2; i++ {
		if err := b.Close(); err != nil {
			t.Fatalf("Close call %d = %v, want nil", i+1, err)
		}
	}
	if len(rec.methods) != 2 {
		t.Fatalf("Close routed %v, want a deregister attempt per call", rec.methods)
	}
}

// TestPluginWorkerBackend_CloseRoutesThroughRouter proves the real (non-seam)
// path: Close goes through ComponentRouter.RouteDaemon to the active daemon
// owner, so it works against a live plugin exactly as Register/Heartbeat do.
func TestPluginWorkerBackend_CloseRoutesThroughRouter(t *testing.T) {
	wire := &entryWireTransport{result: []byte(`{}`)}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("entry", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "entry"}, Source: plugin.SourceProject},
		Transport:  wire,
		State:      plugin.StateActive,
		ActiveComps: map[string]bool{
			"daemon": true,
		},
	})
	t.Cleanup(func() { _ = pm.Close() })

	b := &pluginWorkerBackend{router: plugin.NewComponentRouter(pm)}
	if err := b.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if wire.request == nil || wire.request.Method != daemonproto.MethodWorkerDeregister {
		t.Fatalf("Close did not route %s; request = %+v", daemonproto.MethodWorkerDeregister, wire.request)
	}
}
