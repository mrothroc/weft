package cli

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/plugin"
)

func TestBuildGateRunnerNoReviewProvider(t *testing.T) {
	ctx := context.Background()
	runner := buildGateRunner(plugin.NewPluginManager(), t.TempDir())

	t.Run("non-local gate is unavailable", func(t *testing.T) {
		result, err := runner.RunGates(ctx, []string{"code_review"}, coregate.StageOutput{Data: map[string]any{}})
		if err == nil || result != nil {
			t.Fatalf("RunGates = (%+v, %v), want nil result and provider_unavailable error", result, err)
		}
		var evaluationErr *coregate.EvaluationError
		if !errors.As(err, &evaluationErr) || evaluationErr.Reason != "provider_unavailable" {
			t.Fatalf("error = %T: %v, want EvaluationError with reason provider_unavailable", err, err)
		}
		if got := coregate.ClassifyEvaluationError(ctx, err); got != "provider_unavailable" {
			t.Fatalf("ClassifyEvaluationError = %q, want provider_unavailable", got)
		}
		if evaluationErr.Class != coregate.UnavailabilityUnresolved {
			t.Fatalf("class = %q, want unresolved", evaluationErr.Class)
		}
		// The classification annotation wraps the original provider error.
		var providerErr *coregate.EvaluationError
		if !errors.As(evaluationErr.Err, &providerErr) || providerErr.Reason != "provider_unavailable" || providerErr.Err == nil {
			t.Fatalf("original provider error lost: %v", evaluationErr.Err)
		}
		if got, want := providerErr.Err.Error(), `no active plugin gate provider for non-local gate "code_review"`; got != want {
			t.Fatalf("diagnostic = %q, want %q", got, want)
		}
	})

	t.Run("registered local gate still runs", func(t *testing.T) {
		result, err := runner.RunGates(ctx, []string{"review_clean"}, coregate.StageOutput{})
		if err != nil || result == nil {
			t.Fatalf("RunGates = (%+v, %v), want local result", result, err)
		}
		if !result.Accepted || len(result.Results) != 1 || result.Results[0].GateName != "review_clean" || !result.Results[0].Passed {
			t.Fatalf("local gate was not evaluated: %+v", result)
		}
	})
}

func TestBuildGateRunnerActiveGatesOwner(t *testing.T) {
	pm := plugin.NewPluginManager()
	tr := &fakeDaemonTransport{responses: map[string]json.RawMessage{"evaluate": json.RawMessage(`{"passed":true,"gate_name":"verification","violations":[]}`)}}
	pm.InsertTestPlugin("catalog", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "catalog", Bundle: &plugin.Bundle{Gates: []plugin.BundleGate{{Name: "verification"}}}}, Source: plugin.SourceProject},
		Transport:  tr, State: plugin.StateActive, ActiveComps: map[string]bool{"gates": true},
	})
	if !plugin.NewComponentRouter(pm).HasComponentProvider("gates") {
		t.Fatal("gates owner not active")
	}
	result, err := buildGateRunner(pm, t.TempDir()).RunGates(context.Background(), []string{"verification"}, coregate.StageOutput{Data: map[string]any{"root": t.TempDir()}})
	if err != nil || result == nil || !result.Accepted {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	if len(tr.captured) != 1 || tr.captured[0].component != "gates" || tr.captured[0].method != "evaluate" {
		t.Fatalf("requests=%+v", tr.captured)
	}
}
