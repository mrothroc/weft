package workergates

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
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

func TestWorkerBindingValidationRoute(t *testing.T) {
	var input worker.WorkflowGateInput
	if err := json.Unmarshal([]byte(`{"root":"/fixture","binding":{"index":7,"from":"a","to":"b","gate":"inspect","options":{"foo":true}}}`), &input); err != nil {
		t.Fatal(err)
	}
	for _, data := range []any{input, &input} {
		for _, reply := range []string{`{"gate_name":"inspect","valid":true}`, `{"gate_name":"wrong","valid":true}`, `{"gate_name":"inspect","valid":false}`, `{"gate_name":"inspect","valid":true,"other":1}`, "deadline", "missing"} {
			a, tr, m := unsupportedAdapter(t)
			if err := json.Unmarshal([]byte(`{"supported":false,"reason":"required","binding_validation":true}`), m.Bundle.Gates[0].WorkerContext); err != nil {
				t.Fatal(err)
			}
			tr.response.Result = json.RawMessage(reply)
			if reply == "deadline" {
				tr.err = context.DeadlineExceeded
			}
			if reply == "missing" {
				tr.err = errors.New("no such method")
			}
			_, err := a.validateWorkerInput(t.Context(), []string{"inspect"}, gate.StageOutput{Data: data})
			if len(tr.requests) != 1 || tr.requests[0].Method != "validate_binding" || tr.requests[0].Component != "gates" || string(tr.requests[0].Params) != `{"gate_name":"inspect","options":{"foo":true}}` {
				t.Fatalf("request %+v %v", tr.requests, err)
			}
			if reply == `{"gate_name":"inspect","valid":true}` {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "gate_bindings[7]") || gate.ClassifyEvaluationError(t.Context(), err) != "" {
				t.Fatalf("reply %s: %v", reply, err)
			}
			for _, names := range [][]string{{"other"}, {"inspect", "other"}} {
				if _, err := a.RunGates(t.Context(), names, gate.StageOutput{Data: data}); err == nil || len(tr.requests) != 1 {
					t.Fatalf("mismatched %v: %v", names, err)
				}
			}
			a.RegisterLocalGate("inspect", nilLocalGateRunner{})
			if _, err := a.validateWorkerInput(t.Context(), []string{"inspect"}, gate.StageOutput{Data: data}); err == nil || len(tr.requests) != 1 {
				t.Fatal("options routed locally")
			}
		}
	}
}

type validationFaultTransport struct {
	*catalogTransport
	after func()
}

func (tr *validationFaultTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	defer tr.after()
	return tr.catalogTransport.Send(ctx, req)
}
func TestWorkerBindingValidationPrecedence(t *testing.T) {
	for _, fault := range []string{"drift", "cancel", "lease", "deadline"} {
		t.Run(fault, func(t *testing.T) {
			_, tr, m := unsupportedAdapter(t)
			m.Bundle.Gates[0].WorkerContext.BindingValidation = true
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tr.err = context.DeadlineExceeded
			injected := &validationFaultTransport{catalogTransport: tr, after: func() {}}
			switch fault {
			case "drift":
				injected.after = func() { m.Bundle.Gates[0].WorkerContext.Reason = "changed" }
			case "cancel":
				injected.after = cancel
			case "lease":
				tr.err = executor.ErrLeaseLost
			}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("fixture", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: m, Source: plugin.SourceProject, Dir: "/fixture/provider"}, State: plugin.StateActive, ActiveComps: map[string]bool{"gates": true}, Transport: injected})
			a := NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(pm)))
			def := &process.ProcessDefinition{GateBindings: []process.GateBinding{{Gate: "inspect", From: "a", To: "b", AllowUnresolved: "fixture", OnUnavailable: "allow_if_unresolved", Options: json.RawMessage(`{"value":1}`)}}}
			err := a.ValidateGateContext(ctx, def, process.GateContextScope{Worker: true, Bindings: []int{0}})
			var refusal *process.GateContextError
			if len(tr.requests) != 1 || err == nil ||
				fault == "drift" && !plugin.IsDaemonRestartRequired(err) ||
				fault == "cancel" && !errors.Is(err, context.Canceled) ||
				fault == "lease" && !errors.Is(err, executor.ErrLeaseLost) ||
				fault == "deadline" && (!errors.As(err, &refusal) || gate.ClassifyEvaluationError(ctx, err) != "") {
				t.Fatalf("fault %s: %v rpc=%d", fault, err, len(tr.requests))
			}
		})
	}
}

func TestGatePolicyPreflightBeforeFirstOccurrence(t *testing.T) {
	a, tr, m := unsupportedAdapter(t)
	m.Bundle.Gates[0] = plugin.BundleGate{Name: "inspect", EvaluationTimeout: "75m", ValidateEvaluationPolicy: true}
	tr.response = &plugin.Response{Error: &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "requested 21m, maximum 20m"}}
	def := &process.ProcessDefinition{GateBindings: []process.GateBinding{{Gate: "inspect"}, {Gate: "inspect"}}}
	scope := process.GateContextScope{Worker: true, LoadPolicy: true}
	_, err := a.ObserveGateContext(t.Context(), def, scope)
	if err == nil || !strings.Contains(err.Error(), "requested 21m, maximum 20m") || len(tr.requests) != 1 {
		t.Fatalf("preflight %v calls=%v", err, tr.requests)
	}
	if r := tr.requests[0]; r.Method != "validate_binding" || string(r.Params) != `{"gate_name":"inspect","evaluation_timeout":"1h15m0s"}` {
		t.Fatalf("wrong policy request %s %s", r.Method, r.Params)
	}
	tr.response = &plugin.Response{Result: json.RawMessage(`{"gate_name":"inspect","valid":true}`)}
	validate, err := a.ObserveGateContext(t.Context(), def, scope)
	if err != nil || len(tr.requests) != 2 {
		t.Fatalf("valid preflight %v calls=%d", err, len(tr.requests))
	}
	m.Bundle.Gates[0].EvaluationTimeout = "70m"
	if err := validate(t.Context()); err == nil {
		t.Fatal("accepted changed declaration")
	}
}

func TestWorkerRejectsInsufficientGateWindow(t *testing.T) {
	a, tr, m := unsupportedAdapter(t)
	m.Bundle.Gates[0] = plugin.BundleGate{Name: "inspect", EvaluationTimeout: "75m", ValidateEvaluationPolicy: true}
	scope := process.GateContextScope{Worker: true, LoadPolicy: true, RunDeadline: time.Now().Add(60 * time.Minute)}
	_, err := a.ObserveGateContext(t.Context(), &process.ProcessDefinition{GateBindings: []process.GateBinding{{Gate: "inspect"}}}, scope)
	if err == nil || !strings.Contains(err.Error(), "1h17m") || !strings.Contains(err.Error(), "remaining") || len(tr.requests) != 0 {
		t.Fatalf("expected early refusal: %v, calls=%d", err, len(tr.requests))
	}
}

func TestWorkerGateBudgetAttribution(t *testing.T) {
	a, tr, m := unsupportedAdapter(t)
	m.Bundle.Gates[0] = plugin.BundleGate{Name: "inspect", EvaluationTimeout: "75m"}
	pool, cancelPool := context.WithTimeout(t.Context(), time.Minute)
	defer cancelPool()
	run, cancelRun := executor.WithRunTimeout(t.Context(), time.Minute)
	defer cancelRun()
	parent, cancelParent := executor.WithRunTimeout(pool, time.Hour)
	defer cancelParent()
	for _, tc := range []struct {
		ctx    context.Context
		budget bool
	}{{pool, false}, {run, true}, {parent, false}} {
		_, err := a.RunGatesWithCredential(tc.ctx, []string{"inspect"}, gate.StageOutput{Data: worker.WorkflowGateInput{}}, nil)
		var b *executor.GateRunBudgetError
		if err == nil || errors.As(err, &b) != tc.budget || gate.ClassifyEvaluationError(tc.ctx, err) != "" || len(tr.requests) != 0 {
			t.Fatalf("budget=%v err=%v requests=%d", tc.budget, err, len(tr.requests))
		}
	}
}
