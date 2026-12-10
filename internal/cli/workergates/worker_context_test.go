package workergates

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

func unsupportedAdapter(t *testing.T) (*PluginGateRunnerAdapter, *catalogTransport, *plugin.Manifest) {
	t.Helper()
	var m plugin.Manifest
	err := json.Unmarshal([]byte(`{"name":"fixture","version":"1","components":{"gates":{"enabled":true}},"bundle":{"gates":[{"name":"inspect","worker_context":{"supported":false,"reason":"requires caller document"}}]}}`), &m)
	if err != nil {
		t.Fatal(err)
	}
	tr := &catalogTransport{response: &plugin.Response{Result: json.RawMessage(`{"passed":true,"gate_name":"inspect","violations":[]}`)}}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("fixture", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &m, Source: plugin.SourceProject, Dir: "/fixture/provider"}, State: plugin.StateActive, ActiveComps: map[string]bool{"gates": true}, Transport: tr})
	return NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(pm))), tr, &m
}

func TestWorkerContextAdapterRefusesTypedInput(t *testing.T) {
	input := worker.WorkflowGateInput{Root: t.TempDir()}
	for _, data := range []any{input, &input} {
		a, tr, _ := unsupportedAdapter(t)
		_, err := a.RunGates(t.Context(), []string{"inspect"}, gate.StageOutput{Stage: "active -> done", Data: data})
		var typed *gate.EvaluationError
		if !errors.As(err, &typed) || typed.Reason != "worker_context_unsupported" || gate.ClassifyEvaluationError(t.Context(), err) != "" || len(tr.requests) != 0 {
			t.Fatalf("typed refusal=%v RPC=%d", err, len(tr.requests))
		}
		for _, want := range []string{"inspect", "fixture", "requires caller document", "move the binding"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("missing %q: %v", want, err)
			}
		}
	}
}

func TestWorkerContextAdapterPreservesDirectEvidence(t *testing.T) {
	for _, data := range []any{map[string]any{"document": "provided"}, json.RawMessage(`{"document":"provided"}`)} {
		a, tr, _ := unsupportedAdapter(t)
		got, err := a.RunGates(t.Context(), []string{"inspect"}, gate.StageOutput{Data: data})
		if err != nil || !got.Accepted || len(tr.requests) != 1 {
			t.Fatalf("direct result=%+v RPC=%d err=%v", got, len(tr.requests), err)
		}
	}
}

func TestWorkerContextObservationCannotBeRewritten(t *testing.T) {
	a, _, m := unsupportedAdapter(t)
	declarations, validate, err := a.ObserveGateContexts(t.Context(), []string{"inspect"})
	if err != nil {
		t.Fatal(err)
	}
	// A caller may edit its own observation, but cannot rewrite the captured facts.
	declarations["inspect"].WorkerContext.Supported = true
	m.Bundle.Gates[0].WorkerContext.Supported = true
	if err := validate(t.Context()); !plugin.IsDaemonRestartRequired(err) {
		t.Fatalf("declaration-only change escaped validation: %v", err)
	}
}

func TestWorkerContextLocalRouteDoesNotInheritBundle(t *testing.T) {
	a, _, _ := unsupportedAdapter(t)
	a.RegisterLocalGate("inspect", nilLocalGateRunner{})
	declarations, validate, err := a.ObserveGateContexts(t.Context(), []string{"inspect"})
	if err != nil || declarations["inspect"].WorkerContext != nil {
		t.Fatalf("local route inherited bundle metadata: %v %v", declarations, err)
	}
	if err := validate(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerContextSelectedReviewIgnoresBundle(t *testing.T) {
	a, catalog, _ := unsupportedAdapter(t)
	var m plugin.Manifest
	if err := json.Unmarshal([]byte(`{"name":"judge","components":{"review":{"enabled":true,"handles_gate_types":["inspect"],"config":{"review_kind_by_type":{"inspect":["fixture-kind"]}}}}}`), &m); err != nil {
		t.Fatal(err)
	}
	tr := &catalogTransport{response: &plugin.Response{Result: json.RawMessage(`{"passed":true,"gate_name":"inspect","violations":[]}`)}}
	a.router.ComponentRouter().Manager().InsertTestPlugin("judge", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &m, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"review": true}, Transport: tr})
	got, err := a.RunGates(t.Context(), []string{"inspect"}, gate.StageOutput{Data: worker.WorkflowGateInput{Root: t.TempDir()}})
	if err != nil || !got.Accepted || len(tr.requests) != 1 || len(catalog.requests) != 0 {
		t.Fatalf("selected review vetoed by bundle: result=%+v err=%v", got, err)
	}
}
