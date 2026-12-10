package workergates

import (
	"context"
	"encoding/json"
	"testing"

	coreGate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
)

type providerTransport struct{ response *plugin.Response }

func (t *providerTransport) Send(context.Context, *plugin.Request) (*plugin.Response, error) {
	return t.response, nil
}
func (t *providerTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (t *providerTransport) Close() error { return nil }

type providerLocalGate struct{}

func (providerLocalGate) RunLocal(context.Context, string, coreGate.StageOutput) (*coreGate.GateResult, error) {
	return &coreGate.GateResult{Passed: true, Reason: "local pass"}, nil
}

// TestGateProviderStampsRoutedAndLocalGates proves each evaluated gate names its
// serving plugin: a routed gate names the component owner, and a local gate
// names the bundled plugin that registered it. An unregistered local provider
// stays the empty string rather than guessing.
func TestGateProviderStampsRoutedAndLocalGates(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("fixture-review", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture-review", Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"review": {Enabled: true, Config: map[string]any{"review_kind_by_type": map[string][]string{"code_review": {"change"}}}},
		})}, Source: plugin.SourceProject},
		Transport:   &providerTransport{response: &plugin.Response{Result: json.RawMessage(`{"passed":true,"gate_name":"code_review","violations":[]}`)}},
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"review": true},
	})
	adapter := NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(pm)))
	adapter.RegisterLocalGateWithProvider("review_clean", "weft-local", providerLocalGate{})
	adapter.RegisterLocalGate("unknown_local", providerLocalGate{})

	result, err := adapter.RunGates(t.Context(), []string{"review_clean", "code_review", "unknown_local"}, coreGate.StageOutput{Data: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 3 {
		t.Fatalf("results=%d, want 3", len(result.Results))
	}
	if got := result.Results[0].Provider; got != "weft-local" {
		t.Errorf("local gate provider=%q, want weft-local", got)
	}
	if got := result.Results[1].Provider; got != "fixture-review" {
		t.Errorf("routed gate provider=%q, want fixture-review", got)
	}
	if got := result.Results[2].Provider; got != "" {
		t.Errorf("unknown-provider local gate provider=%q, want empty", got)
	}
}
