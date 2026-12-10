package transition

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

// def builds a tiny ProcessDefinition with the supplied gate bindings.
// Tests use this rather than parsing real YAML so they exercise the runner
// surface in isolation.
func def(bindings ...process.GateBinding) *process.ProcessDefinition {
	return &process.ProcessDefinition{
		GateBindings: bindings,
	}
}

func passGate(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
	return gate.GateResult{Passed: true}, nil
}

func failGate(violationType, msg string) GateFunc {
	return func(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
		return gate.GateResult{
			Passed: false,
			Violations: []gate.Violation{{
				Type:        violationType,
				Description: msg,
				Severity:    "critical",
			}},
		}, nil
	}
}

type stubGate struct {
	name   string
	result gate.GateResult
}

func (g *stubGate) Name() string        { return g.name }
func (g *stubGate) Type() gate.GateType { return gate.Deterministic }
func (g *stubGate) Check(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
	return g.result, nil
}

type stubFamily struct {
	name  string
	stage string
	gates []gate.Gate
}

func (f *stubFamily) Name() string  { return f.name }
func (f *stubFamily) Stage() string { return f.stage }
func (f *stubFamily) Gates() []gate.Gate {
	return f.gates
}

func TestRun_NoBindingPasses(t *testing.T) {
	got, err := Run(context.Background(), def(), "in_progress", "deployed", gate.StageOutput{}, nil)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !got.Accepted {
		t.Errorf("Accepted = false, want true on unbinded transition")
	}
	if len(got.Violations) != 0 {
		t.Errorf("Violations = %v, want empty", got.Violations)
	}
}

func TestRun_BoundGatePasses(t *testing.T) {
	d := def(process.GateBinding{From: "in_progress", To: "deployed", Gate: "release_shipped"})
	gates := map[string]GateFunc{"release_shipped": passGate}

	got, err := Run(context.Background(), d, "in_progress", "deployed", gate.StageOutput{}, gates)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !got.Accepted {
		t.Errorf("Accepted = false; want true. Violations: %v", got.Violations)
	}
}

func TestRun_BoundGateFails(t *testing.T) {
	d := def(process.GateBinding{From: "in_progress", To: "deployed", Gate: "release_shipped"})
	gates := map[string]GateFunc{
		"release_shipped": failGate("git_state", "worktree dirty"),
	}

	got, err := Run(context.Background(), d, "in_progress", "deployed", gate.StageOutput{}, gates)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got.Accepted {
		t.Error("Accepted = true; want false when bound gate produced violations")
	}
	if len(got.Violations) != 1 || got.Violations[0].Type != "git_state" {
		t.Errorf("Violations = %v; want one git_state violation", got.Violations)
	}
}

func TestRun_MultipleGatesAggregate(t *testing.T) {
	d := def(
		process.GateBinding{From: "in_progress", To: "deployed", Gate: "tasks_complete"},
		process.GateBinding{From: "in_progress", To: "deployed", Gate: "release_shipped"},
	)
	gates := map[string]GateFunc{
		"tasks_complete":  failGate("completeness", "2 tasks pending"),
		"release_shipped": failGate("git_state", "worktree dirty"),
	}

	got, err := Run(context.Background(), d, "in_progress", "deployed", gate.StageOutput{}, gates)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got.Accepted {
		t.Error("Accepted = true; want false when multiple gates fail")
	}
	if len(got.Violations) != 2 {
		t.Fatalf("Violations count = %d; want 2", len(got.Violations))
	}
	// Order: YAML order = insertion order in def() above
	if got.Violations[0].Type != "completeness" || got.Violations[1].Type != "git_state" {
		t.Errorf("Violations not in binding order: %v", got.Violations)
	}
}

func TestRun_AggregationPreservesResultsViolationsAnnotations(t *testing.T) {
	v1 := gate.Violation{Type: "one", Description: "first", Severity: "high"}
	v2 := gate.Violation{Type: "two", Description: "second", Severity: "medium"}
	v3 := gate.Violation{Type: "three", Description: "third", Severity: "low"}

	d := def(
		process.GateBinding{From: "start", To: "finish", Gate: "A-binding-name"},
		process.GateBinding{From: "start", To: "finish", Gate: "B-binding-name"},
	)
	gates := map[string]GateFunc{
		"A-binding-name": func(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
			return gate.GateResult{
				Passed:      false,
				Violations:  []gate.Violation{v1},
				Annotations: []any{"a1"},
			}, nil
		},
		"B-binding-name": func(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
			return gate.GateResult{
				Passed:      false,
				Violations:  []gate.Violation{v2, v3},
				Annotations: []any{"ignored"},
			}, nil
		},
	}

	got, err := Run(context.Background(), d, "start", "finish", gate.StageOutput{}, gates)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got.Accepted {
		t.Fatal("Accepted = true; want false")
	}
	if len(got.Results) != 2 {
		t.Fatalf("Results count = %d; want 2", len(got.Results))
	}
	if got.Results[0].GateName != "A-binding-name" || got.Results[1].GateName != "B-binding-name" {
		t.Fatalf("Results GateName = [%q %q]; want binding names", got.Results[0].GateName, got.Results[1].GateName)
	}
	if !reflect.DeepEqual(got.Results[0].Violations, []gate.Violation{v1}) {
		t.Fatalf("Results[0].Violations = %v; want [%v]", got.Results[0].Violations, v1)
	}
	if !reflect.DeepEqual(got.Results[1].Violations, []gate.Violation{v2, v3}) {
		t.Fatalf("Results[1].Violations = %v; want [%v %v]", got.Results[1].Violations, v2, v3)
	}
	if !reflect.DeepEqual(got.Violations, []gate.Violation{v1, v2, v3}) {
		t.Fatalf("Violations = %v; want [%v %v %v]", got.Violations, v1, v2, v3)
	}
	if !reflect.DeepEqual(got.Annotations, []any{"a1", nil, nil}) {
		t.Fatalf("Annotations = %#v; want %#v", got.Annotations, []any{"a1", nil, nil})
	}
}

func TestRun_GateNameStampingPreservesSelfSetName(t *testing.T) {
	d := def(
		process.GateBinding{From: "start", To: "finish", Gate: "bound-a"},
		process.GateBinding{From: "start", To: "finish", Gate: "bound-b"},
	)
	gates := map[string]GateFunc{
		"bound-a": func(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
			return gate.GateResult{Passed: true, GateName: "self-set"}, nil
		},
		"bound-b": func(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
			return gate.GateResult{Passed: true}, nil
		},
	}

	got, err := Run(context.Background(), d, "start", "finish", gate.StageOutput{}, gates)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(got.Results) != 2 {
		t.Fatalf("Results count = %d; want 2", len(got.Results))
	}
	if got.Results[0].GateName != "self-set" {
		t.Errorf("Results[0].GateName = %q; want self-set", got.Results[0].GateName)
	}
	if got.Results[1].GateName != "bound-b" {
		t.Errorf("Results[1].GateName = %q; want bound-b", got.Results[1].GateName)
	}
}

func TestRun_StagePropagatedFromEvidence(t *testing.T) {
	evidence := gate.StageOutput{Stage: "validation"}

	got, err := Run(context.Background(), def(), "start", "finish", evidence, nil)
	if err != nil {
		t.Fatalf("unbound err: %v", err)
	}
	if got.Stage != "validation" {
		t.Fatalf("unbound Stage = %q; want validation", got.Stage)
	}

	d := def(process.GateBinding{From: "start", To: "finish", Gate: "check"})
	gates := map[string]GateFunc{"check": passGate}
	got, err = Run(context.Background(), d, "start", "finish", evidence, gates)
	if err != nil {
		t.Fatalf("bound err: %v", err)
	}
	if got.Stage != "validation" {
		t.Fatalf("bound Stage = %q; want validation", got.Stage)
	}
}

func TestRun_EquivalenceWithGateRunner(t *testing.T) {
	v1 := gate.Violation{Type: "one", Description: "first", Severity: "high"}
	v2 := gate.Violation{Type: "two", Description: "second", Severity: "medium"}
	v3 := gate.Violation{Type: "three", Description: "third", Severity: "low"}

	names := []string{"gate-a", "gate-b", "gate-c"}
	results := []gate.GateResult{
		{
			Reason:      "fixture verdict",
			Passed:      false,
			GateName:    "gate-a",
			Violations:  []gate.Violation{v1},
			Annotations: []any{"a1"},
		},
		{
			Passed:      false,
			GateName:    "gate-b",
			Violations:  []gate.Violation{v2, v3},
			Annotations: []any{"ignored"},
		},
		{
			Passed:      true,
			GateName:    "gate-c",
			Annotations: []any{"stray"},
		},
	}

	familyGates := make([]gate.Gate, 0, len(names))
	transitionGates := make(map[string]GateFunc, len(names))
	bindings := make([]process.GateBinding, 0, len(names))
	for i, name := range names {
		result := results[i]
		familyGates = append(familyGates, &stubGate{name: name, result: result})
		transitionGates[name] = func(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
			return result, nil
		}
		bindings = append(bindings, process.GateBinding{From: "start", To: "finish", Gate: name})
	}

	runnerResult, err := gate.NewGateRunner(nil).Run(context.Background(), &stubFamily{
		name:  "family",
		stage: "validation",
		gates: familyGates,
	}, gate.StageOutput{Stage: "validation"})
	if err != nil {
		t.Fatalf("gate runner err: %v", err)
	}

	transitionResult, err := Run(context.Background(), def(bindings...), "start", "finish", gate.StageOutput{Stage: "validation"}, transitionGates)
	if err != nil {
		t.Fatalf("transition err: %v", err)
	}

	if transitionResult.Reason != "fixture verdict" || transitionResult.Reason != runnerResult.Reason || !reflect.DeepEqual(transitionResult.Results, runnerResult.Results) {
		t.Fatalf("transition verdict reasons: %+v versus %+v", transitionResult, runnerResult)
	}
	if !reflect.DeepEqual(transitionResult.Violations, runnerResult.Violations) {
		t.Fatalf("Violations = %v; want %v", transitionResult.Violations, runnerResult.Violations)
	}
	if !reflect.DeepEqual(transitionResult.Annotations, runnerResult.Annotations) {
		t.Fatalf("Annotations = %#v; want %#v", transitionResult.Annotations, runnerResult.Annotations)
	}
}

func TestRun_UnknownGateNameIsFatal(t *testing.T) {
	d := def(process.GateBinding{From: "in_progress", To: "deployed", Gate: "release_shipped"})
	// gates map intentionally missing "release_shipped"
	_, err := Run(context.Background(), d, "in_progress", "deployed", gate.StageOutput{}, map[string]GateFunc{})
	if err == nil {
		t.Fatal("err = nil; want ErrGateNotFound")
	}
	if !errors.Is(err, ErrGateNotFound) {
		t.Errorf("err = %v; want ErrGateNotFound", err)
	}
	if !strings.Contains(err.Error(), "release_shipped") {
		t.Errorf("err message should name the missing gate; got: %v", err)
	}
}

func TestRun_BindingForDifferentTransitionIgnored(t *testing.T) {
	// Binding is for in_progress→deployed. Test asks about planned→in_progress.
	// Should pass even though "missing_gate" isn't in the gates map — because
	// the binding doesn't apply to the asked-about transition.
	d := def(process.GateBinding{From: "in_progress", To: "deployed", Gate: "missing_gate"})
	got, err := Run(context.Background(), d, "planned", "in_progress", gate.StageOutput{}, nil)
	if err != nil {
		t.Fatalf("err: %v; want pass on transition with no bindings", err)
	}
	if !got.Accepted {
		t.Errorf("Accepted = false; want true")
	}
}

func TestRun_NilDef(t *testing.T) {
	if _, err := Run(context.Background(), nil, "a", "b", gate.StageOutput{}, nil); err == nil {
		t.Error("expected error on nil ProcessDefinition")
	}
}

func TestRun_GateExecutionErrorBubblesUp(t *testing.T) {
	d := def(process.GateBinding{From: "a", To: "b", Gate: "g"})
	gates := map[string]GateFunc{
		"g": func(_ context.Context, _ gate.StageOutput) (gate.GateResult, error) {
			return gate.GateResult{}, errors.New("network down")
		},
	}
	_, err := Run(context.Background(), d, "a", "b", gate.StageOutput{}, gates)
	if err == nil {
		t.Fatal("err = nil; want error from failing GateFunc")
	}
	if !strings.Contains(err.Error(), "network down") {
		t.Errorf("err should wrap GateFunc error; got: %v", err)
	}
}

func TestBoundGates(t *testing.T) {
	d := def(
		process.GateBinding{From: "in_progress", To: "deployed", Gate: "tasks_complete"},
		process.GateBinding{From: "in_progress", To: "deployed", Gate: "release_shipped"},
		process.GateBinding{From: "planned", To: "in_progress", Gate: "plan_approved"},
	)

	got := BoundGates(d, "in_progress", "deployed")
	if len(got) != 2 || got[0] != "tasks_complete" || got[1] != "release_shipped" {
		t.Errorf("BoundGates() = %v; want [tasks_complete release_shipped]", got)
	}

	got = BoundGates(d, "planned", "in_progress")
	if len(got) != 1 || got[0] != "plan_approved" {
		t.Errorf("BoundGates() = %v; want [plan_approved]", got)
	}

	got = BoundGates(d, "in_progress", "cancelled")
	if len(got) != 0 {
		t.Errorf("BoundGates() = %v; want empty for unbinded transition", got)
	}

	got = BoundGates(nil, "a", "b")
	if got != nil {
		t.Errorf("BoundGates(nil) = %v; want nil", got)
	}
}
