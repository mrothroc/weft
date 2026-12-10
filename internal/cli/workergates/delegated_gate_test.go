package workergates

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/plugintest/delegatedgate"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestDelegatedWorkerGateChild(t *testing.T) {
	if endpoint, ok := delegatedgate.ChildEndpoint(os.Args); ok {
		if err := delegatedgate.Serve(t.Context(), os.Stdin, os.Stdout, os.Stderr, endpoint); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
}

func TestWorkerGateAdapterUsesAcquisitionReader(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest([]byte(`
name: delegated-fixture
version: 1.0.0
transport: stdio
binary: fixture
components:
  review:
    enabled: true
    handles_gate_types: [diagnostic, ordinary]
    config: {review_kind_by_type: {diagnostic: [fixture-kind], ordinary: []}}
    delegated_gate_methods:
      - method: evaluate
        gates: [diagnostic]
`))
	if err != nil {
		t.Fatal(err)
	}
	tpt := plugin.NewRecoverableTransport(self, plugin.DefaultRecoveryConfig(), delegatedgate.ChildArgs("TestDelegatedWorkerGateChild", "")...)
	t.Cleanup(func() { _ = tpt.Close() })
	manager := plugin.NewPluginManager()
	manager.LoadEmbeddedWithTransport(manifest, tpt)
	if err := manager.Activate(manifest.Name, []string{"review"}); err != nil {
		t.Fatal(err)
	}
	adapter := NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(manager)))
	const token = "fixture-worker-adapter-bearer"
	lease := delegatedgate.NewLease(t.Context(), "task", token, time.Now().Add(time.Minute))
	t.Cleanup(lease.Close)
	var reads int
	reader := lease.Reader()
	read := func(ctx context.Context) (*wire.GateExecutionCredential, time.Time, context.Context, error) {
		reads++
		return reader(ctx)
	}
	_, err = adapter.RunGatesWithCredential(t.Context(), []string{"diagnostic"}, gate.StageOutput{}, read)
	var refusal *plugin.ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != "fixture_diagnostic" || strings.Contains(err.Error(), token) || reads < 2 {
		t.Fatalf("delegated worker call did not receive safe diagnostics from fresh reads: %v", err)
	}
	lease.Close()
	_, err = adapter.RunGatesWithCredential(t.Context(), []string{"diagnostic"}, gate.StageOutput{}, read)
	if !errors.As(err, &refusal) || refusal.ErrorKind() != "worker_session_unavailable" {
		t.Fatalf("released worker gate call was not refused: %v", err)
	}
}

func TestPoolGateAdapterRefusesDroppedReaderOnBothRoutes(t *testing.T) {
	for _, component := range []string{"review", "gates"} {
		t.Run(component, func(t *testing.T) {
			manifest, err := plugin.ParseManifest([]byte(`{
				"name":"gate-fixture","version":"1","transport":"stdio","binary":"fixture",
				"components":{"` + component + `":{"enabled":true,"handles_gate_types":["declared"],
					"config":{"review_kind_by_type":{"declared":["fixture-kind"]}},"delegated_gate_methods":[{"method":"evaluate","gates":["declared"]}]}},
				"bundle":{"gates":[{"name":"declared","description":"Fixture gate"}]}
			}`))
			if err != nil {
				t.Fatal(err)
			}
			manager := plugin.NewPluginManager()
			tpt := plugin.NewEmbeddedTransport()
			t.Cleanup(func() { _ = tpt.Close() })
			manager.LoadEmbeddedWithTransport(manifest, tpt)
			if err := manager.Activate(manifest.Name, []string{component}); err != nil {
				t.Fatal(err)
			}
			adapter := NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(manager)))
			binding := executor.LeaseBinding{Run: executor.RunBinding{Placement: "adhoc"}}
			ctx := executor.WithLeaseBinding(wire.WithRequiredGateCredential(t.Context()), binding)
			_, err = adapter.RunGates(ctx, []string{"declared"}, gate.StageOutput{Data: map[string]any{"placement": "adhoc"}})
			var refusal *plugin.ProtocolError
			if !errors.As(err, &refusal) || refusal.ErrorKind() != "worker_session_unavailable" {
				t.Fatalf("pool gate with dropped reader reached the %s transport: %v", component, err)
			}
		})
	}
}
