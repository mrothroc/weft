//go:build unix

package dispatch_test

import (
	"os"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/plugintest/delegatedgate"
)

func TestDeclaredGateAdhocUsesProviderSession(t *testing.T) {
	if endpoint, ok := delegatedgate.ChildEndpoint(os.Args); ok {
		if err := delegatedgate.Serve(t.Context(), os.Stdin, os.Stdout, os.Stderr, endpoint); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	for _, tc := range []struct {
		name     string
		workflow bool
		calls    int32
	}{
		{name: "single-shot", calls: 1},
		{name: "workflow", workflow: true, calls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runAdhocProviderSession(t, tc.workflow, tc.calls)
		})
	}
}

func runAdhocProviderSession(t *testing.T, workflow bool, wantCalls int32) {
	t.Helper()
	endpoint := delegatedgate.NewSessionEndpoint(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, adhoc, deps := adhocFixture(t, workflow)
	manifest, err := plugin.ParseManifest(delegatedgate.Manifest(self, adhoc.GateNames[0]))
	if err != nil {
		t.Fatal(err)
	}
	transport := plugin.NewRecoverableTransport(self, plugin.DefaultRecoveryConfig(), delegatedgate.ChildArgs("TestDeclaredGateAdhocUsesProviderSession", endpoint.SessionEndpoint())...)
	t.Cleanup(func() { _ = transport.Close() })
	manager := plugin.NewPluginManager()
	manager.LoadEmbeddedWithTransport(manifest, transport)
	if err := manager.Activate(manifest.Name, []string{"review"}); err != nil {
		t.Fatal(err)
	}
	adhoc.Capabilities = runcomposition.NewCapabilities(plugin.NewComponentRouter(manager))
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err != nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportComplete {
		t.Fatalf("ad hoc run did not complete: observation=%+v, error=%v", out.Observation, err)
	}
	if got := endpoint.Authenticated(); got != wantCalls || endpoint.ReviewKind() != "fixture-kind" {
		t.Fatalf("provider session calls=%d, want %d, review_kind=%q, want fixture-kind", got, wantCalls, endpoint.ReviewKind())
	}
}
