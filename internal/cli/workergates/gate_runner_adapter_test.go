package workergates

import (
	"context"
	"fmt"
	"strings"
	"syscall"
	"testing"

	coreGate "wefthq.dev/weft/core/gate"
	corePlugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

type crashTransport struct{}

func (c *crashTransport) Send(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	return nil, &plugin.ProtocolError{
		Code:    "PLUGIN_CRASHED",
		Message: "plugin process exited unexpectedly",
	}
}

func (c *crashTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (c *crashTransport) Close() error { return nil }

type brokenPipeTransport struct{}

func (b *brokenPipeTransport) Send(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	return nil, fmt.Errorf("writing to plugin stdin: %w", syscall.EPIPE)
}

func (b *brokenPipeTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (b *brokenPipeTransport) Close() error { return nil }

type nilLocalGateRunner struct{}

func (n nilLocalGateRunner) RunLocal(_ context.Context, _ string, _ coreGate.StageOutput) (*coreGate.GateResult, error) {
	return nil, nil
}

// newAdapterWithTransport assembles a PluginGateRunnerAdapter whose router
// reaches a single managed plugin with the supplied transport. The plugin is
// registered with an active "review" component so the adapter dispatches
// provider gates to the transport.
func newAdapterWithTransport(t *testing.T, transport plugin.Transport) *PluginGateRunnerAdapter {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("example-cloud", &plugin.ManagedPlugin{
		Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "example-cloud", Components: plugin.NewComponentMap(map[string]*plugin.Component{"review": {Enabled: true, Config: map[string]any{"review_kind_by_type": map[string][]string{"code_review": {"fixture-kind"}, "remote": {"fixture-kind"}}}}})}, Source: plugin.SourceProject},
		Transport:   transport,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"review": true},
	})
	return NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(pm)))
}

func TestPluginGateRunnerAdapter_FailsHardOnPluginCrash(t *testing.T) {
	adapter := newAdapterWithTransport(t, &crashTransport{})

	_, err := adapter.RunGates(context.Background(), []string{"code_review"}, coreGate.StageOutput{
		Stage: "execute",
		Data:  map[string]any{"Root": t.TempDir()},
	})
	if err == nil {
		t.Fatal("expected plugin crash to fail gate run")
	}
	if !strings.Contains(err.Error(), "plugin crash") {
		t.Fatalf("expected plugin crash error, got %v", err)
	}
}

func TestPluginGateRunnerAdapter_DetectsBrokenPipeAsPluginCrash(t *testing.T) {
	adapter := newAdapterWithTransport(t, &brokenPipeTransport{})

	_, err := adapter.RunGates(context.Background(), []string{"code_review"}, coreGate.StageOutput{
		Stage: "execute",
		Data:  map[string]any{"Root": t.TempDir()},
	})
	if err == nil {
		t.Fatal("expected broken pipe to fail gate run")
	}
	if !corePlugin.IsPluginCrash(err) {
		t.Fatalf("expected broken pipe to be classified as plugin crash, got %v", err)
	}
}

func TestPluginGateRunnerAdapter_NoProviderFailsNonLocalGate(t *testing.T) {
	adapter := NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(plugin.NewPluginManager())))

	_, err := adapter.RunGates(context.Background(), []string{"code_review"}, coreGate.StageOutput{
		Stage: "execute",
		Data:  map[string]any{"Root": t.TempDir()},
	})
	if err == nil {
		t.Fatal("expected missing provider to fail non-local gate")
	}
	if got := coreGate.ClassifyEvaluationError(context.Background(), err); got != "provider_unavailable" {
		t.Fatalf("classification = %q", got)
	}
	if !strings.Contains(err.Error(), "no active plugin gate provider") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPluginGateRunnerAdapter_LocalGateNilResultFails(t *testing.T) {
	adapter := NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(plugin.NewPluginManager())))
	adapter.RegisterLocalGate("local_check", nilLocalGateRunner{})

	_, err := adapter.RunGates(context.Background(), []string{"local_check"}, coreGate.StageOutput{
		Stage: "execute",
		Data:  map[string]any{"Root": t.TempDir()},
	})
	if err == nil {
		t.Fatal("expected nil local gate result to fail gate run")
	}
	if !strings.Contains(err.Error(), `local gate "local_check" returned nil result`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestClassifyPluginGateError_PreservesHardFailureForNonCrashErrors(t *testing.T) {
	err := classifyPluginGateError("code_review", fmt.Errorf("provider unavailable"))
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), `plugin gate "code_review" failed`) {
		t.Fatalf("unexpected error: %v", err)
	}
	if corePlugin.IsPluginCrash(err) {
		t.Fatalf("non-crash gate error was misclassified as plugin crash: %v", err)
	}
}

type localReasonGate struct{}

func (localReasonGate) RunLocal(context.Context, string, coreGate.StageOutput) (*coreGate.GateResult, error) {
	return &coreGate.GateResult{Passed: true, Reason: "local pass"}, nil
}

func TestPluginGateRunnerReasonSelectsRejection(t *testing.T) {
	adapter := newAdapterWithTransport(t, &catalogTransport{response: &plugin.Response{Result: []byte(`{"passed":false,"gate_name":"remote","reason":"plugin rejection","violations":[]}`)}})
	adapter.RegisterLocalGate("local", localReasonGate{})
	result, err := adapter.RunGates(t.Context(), []string{"local", "remote"}, coreGate.StageOutput{Data: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Accepted || result.Reason != "plugin rejection" || len(result.Results) != 2 || result.Results[0].Reason != "local pass" || result.Results[1].Reason != "plugin rejection" {
		t.Fatalf("aggregated verdict: %+v", result)
	}
}
