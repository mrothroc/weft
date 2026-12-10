package process_test

import (
	"os"
	"testing"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/plugintest/delegatedgate"
	hostprocess "wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestDeclaredGateHostTransitionUsesProviderSession(t *testing.T) {
	if endpoint, ok := delegatedgate.ChildEndpoint(os.Args); ok {
		if err := delegatedgate.Serve(t.Context(), os.Stdin, os.Stdout, os.Stderr, endpoint); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	endpoint := delegatedgate.NewSessionEndpoint(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := "declared"
	manifest, err := plugin.ParseManifest(delegatedgate.Manifest(self, name))
	if err != nil {
		t.Fatal(err)
	}
	transport := plugin.NewRecoverableTransport(self, plugin.DefaultRecoveryConfig(), delegatedgate.ChildArgs(t.Name(), endpoint.SessionEndpoint())...)
	t.Cleanup(func() { _ = transport.Close() })
	manager := plugin.NewPluginManager()
	manager.LoadEmbeddedWithTransport(manifest, transport)
	if err := manager.Activate(manifest.Name, []string{"review"}); err != nil {
		t.Fatal(err)
	}
	def := &process.ProcessDefinition{Name: "fixture", GateBindings: []process.GateBinding{{Gate: name}}}
	orchestrator, err := hostprocess.NewOrchestratorFromDeps(hostprocess.OrchestratorDeps{
		Def: def, SM: process.NewStateMachine(def), Gates: hostprocess.NewGateRegistry(),
		Preconditions: hostprocess.NewPreconditionRegistry(),
		GateRouter:    plugin.NewProcessGateRouter(plugin.NewComponentRouter(manager)),
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := orchestrator.RunGate(t.Context(), name, nil)
	if err != nil || result == nil || !result.Passed || endpoint.Authenticated() != 1 || endpoint.ReviewKind() != "fixture-kind" {
		t.Fatalf("host gate did not pass through the provider session: %v", err)
	}
}
