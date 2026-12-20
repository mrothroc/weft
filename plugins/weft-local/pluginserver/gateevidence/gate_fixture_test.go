package gateevidence_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

// gatePlugin opens the store-less plugin the gate bridge serves for root.
func gatePlugin(t *testing.T, root string) *weftlocal.Plugin {
	t.Helper()
	pool := t.TempDir()
	if err := os.Chmod(pool, 0700); err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithProjectRoot(root), weftlocal.WithRuntimeInputs(runtimepath.Inputs{RuntimeDir: pool, Home: t.TempDir()}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	return plugin
}

// gateRegistry is the typed gate set the plugin serves for root.
func gateRegistry(t *testing.T, root string) map[string]gate.Gate {
	t.Helper()
	return pluginserver.GateRegistry(gatePlugin(t, root))
}

// gateEvaluateHandler routes gates.evaluate through the plugin's dispatch
// registry, the handler a host request reaches.
func gateEvaluateHandler(t *testing.T, root string) pluginserver.MethodHandler {
	t.Helper()
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterGateHandlers(registry, gatePlugin(t, root))
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return registry.HandleRequest(ctx, "run-evidence-fixture", "gates", "evaluate", params)
	}
}
