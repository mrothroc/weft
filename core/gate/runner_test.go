package gate

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

// --- test doubles ---

// stubGate is a Gate implementation for testing.
type stubGate struct {
	name   string
	gtype  GateType
	result GateResult
	err    error
	called bool
}

func (g *stubGate) Name() string   { return g.name }
func (g *stubGate) Type() GateType { return g.gtype }
func (g *stubGate) Check(_ context.Context, _ StageOutput) (GateResult, error) {
	g.called = true
	return g.result, g.err
}

// stubFamily groups stubGates into a GateFamily.
type stubFamily struct {
	name  string
	stage string
	gates []Gate
}

func (f *stubFamily) Name() string  { return f.name }
func (f *stubFamily) Stage() string { return f.stage }
func (f *stubFamily) Gates() []Gate { return f.gates }

// --- tests ---

func TestRunResult_Merge(t *testing.T) {
	v1 := Violation{Type: "one", Description: "first", Severity: "high"}
	v2 := Violation{Type: "two", Description: "second", Severity: "medium"}

	tests := []struct {
		name            string
		gr              GateResult
		wantAccepted    bool
		wantViolations  int
		wantAnnotations []any
	}{
		{
			name: "matched lengths appends annotations verbatim",
			gr: GateResult{
				Passed:      true,
				GateName:    "matched",
				Violations:  []Violation{v1},
				Annotations: []any{"a1"},
			},
			wantAccepted:    true,
			wantViolations:  1,
			wantAnnotations: []any{"a1"},
		},
		{
			name: "matched zero lengths appends nothing",
			gr: GateResult{
				Passed:   true,
				GateName: "empty",
			},
			wantAccepted:    true,
			wantViolations:  0,
			wantAnnotations: nil,
		},
		{
			name: "mismatched annotations with violations pads nil entries",
			gr: GateResult{
				Passed:      false,
				GateName:    "padded",
				Violations:  []Violation{v1, v2},
				Annotations: []any{"ignored"},
			},
			wantAccepted:    false,
			wantViolations:  2,
			wantAnnotations: []any{nil, nil},
		},
		{
			name: "mismatched annotations without violations are dropped",
			gr: GateResult{
				Passed:      true,
				GateName:    "dropped",
				Annotations: []any{"stray"},
			},
			wantAccepted:    true,
			wantViolations:  0,
			wantAnnotations: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := &RunResult{Accepted: true}
			result.Merge(tt.gr)

			if result.Accepted != tt.wantAccepted {
				t.Fatalf("Accepted = %v, want %v", result.Accepted, tt.wantAccepted)
			}
			if len(result.Results) != 1 {
				t.Fatalf("expected 1 result, got %d", len(result.Results))
			}
			if len(result.Violations) != tt.wantViolations {
				t.Fatalf("expected %d violations, got %d", tt.wantViolations, len(result.Violations))
			}
			if !reflect.DeepEqual(result.Annotations, tt.wantAnnotations) {
				t.Fatalf("Annotations = %#v, want %#v", result.Annotations, tt.wantAnnotations)
			}
			if len(result.Annotations) != len(result.Violations) {
				t.Fatalf("annotation length %d is not aligned with violation length %d", len(result.Annotations), len(result.Violations))
			}
		})
	}

	t.Run("keeps alignment across consecutive merges", func(t *testing.T) {
		result := &RunResult{Accepted: true}
		result.Merge(GateResult{
			Passed:      false,
			GateName:    "gate-1",
			Violations:  []Violation{v1},
			Annotations: []any{"a1"},
		})
		if result.Accepted {
			t.Fatal("expected Accepted=false after first failing result")
		}
		result.Merge(GateResult{
			Passed:      false,
			GateName:    "gate-2",
			Violations:  []Violation{v1, v2},
			Annotations: []any{"ignored"},
		})
		result.Merge(GateResult{
			Passed:   true,
			GateName: "gate-3",
		})

		if result.Accepted {
			t.Fatal("expected Accepted=false after failing result")
		}
		if len(result.Results) != 3 {
			t.Fatalf("expected 3 results, got %d", len(result.Results))
		}
		if len(result.Violations) != 3 {
			t.Fatalf("expected 3 violations, got %d", len(result.Violations))
		}
		wantAnnotations := []any{"a1", nil, nil}
		if !reflect.DeepEqual(result.Annotations, wantAnnotations) {
			t.Fatalf("Annotations = %#v, want %#v", result.Annotations, wantAnnotations)
		}
	})
}

func TestGateRunner_AllPass(t *testing.T) {
	g1 := &stubGate{
		name:  "gate-a",
		gtype: Deterministic,
		result: GateResult{
			Passed:   true,
			GateName: "gate-a",
		},
	}
	g2 := &stubGate{
		name:  "gate-b",
		gtype: Deterministic,
		result: GateResult{
			Passed:   true,
			GateName: "gate-b",
		},
	}

	family := &stubFamily{
		name:  "quality-gates",
		stage: "build",
		gates: []Gate{g1, g2},
	}

	runner := NewGateRunner(nil)
	result, err := runner.Run(context.Background(), family, StageOutput{Stage: "build", Data: "test"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !result.Accepted {
		t.Error("expected Accepted=true when all gates pass")
	}
	if len(result.Results) != 2 {
		t.Errorf("expected 2 results, got %d", len(result.Results))
	}
	if len(result.Violations) != 0 {
		t.Errorf("expected 0 violations, got %d", len(result.Violations))
	}
	if result.GateFamilyName != "quality-gates" {
		t.Errorf("expected family name %q, got %q", "quality-gates", result.GateFamilyName)
	}
	if result.Stage != "build" {
		t.Errorf("expected stage %q, got %q", "build", result.Stage)
	}
}

func TestGateRunner_AnyFails(t *testing.T) {
	v1 := Violation{Type: "completeness", Description: "missing section", Severity: "high"}
	v2 := Violation{Type: "correctness", Description: "wrong value", Severity: "critical"}

	g1 := &stubGate{
		name:  "gate-pass",
		gtype: Deterministic,
		result: GateResult{
			Passed:   true,
			GateName: "gate-pass",
		},
	}
	g2 := &stubGate{
		name:  "gate-fail",
		gtype: Deterministic,
		result: GateResult{
			Passed:     false,
			GateName:   "gate-fail",
			Violations: []Violation{v1, v2},
		},
	}

	family := &stubFamily{
		name:  "quality-gates",
		stage: "design",
		gates: []Gate{g1, g2},
	}

	runner := NewGateRunner(nil)
	result, err := runner.Run(context.Background(), family, StageOutput{Stage: "design"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result.Accepted {
		t.Error("expected Accepted=false when a gate fails")
	}
	if len(result.Violations) != 2 {
		t.Errorf("expected 2 violations, got %d", len(result.Violations))
	}
	if result.Violations[0].Type != "completeness" {
		t.Errorf("expected violation type %q, got %q", "completeness", result.Violations[0].Type)
	}
	if result.Violations[1].Type != "correctness" {
		t.Errorf("expected violation type %q, got %q", "correctness", result.Violations[1].Type)
	}
}

func TestGateRunner_AnnotationsAggregation(t *testing.T) {
	v1 := Violation{Type: "one", Description: "first", Severity: "high"}
	v2 := Violation{Type: "two", Description: "second", Severity: "medium"}
	v3 := Violation{Type: "three", Description: "third", Severity: "low"}
	a1 := "g1-annotation"

	g1 := &stubGate{
		name:  "gate-1",
		gtype: Deterministic,
		result: GateResult{
			Passed:      false,
			GateName:    "gate-1",
			Violations:  []Violation{v1},
			Annotations: []any{a1},
		},
	}
	g2 := &stubGate{
		name:  "gate-2",
		gtype: Deterministic,
		result: GateResult{
			Passed:      false,
			GateName:    "gate-2",
			Violations:  []Violation{v2, v3},
			Annotations: []any{"ignored"},
		},
	}
	g3 := &stubGate{
		name:  "gate-3",
		gtype: Deterministic,
		result: GateResult{
			Passed:      true,
			GateName:    "gate-3",
			Annotations: []any{"stray"},
		},
	}

	family := &stubFamily{
		name:  "annotation-family",
		stage: "check",
		gates: []Gate{g1, g2, g3},
	}

	runner := NewGateRunner(nil)
	result, err := runner.Run(context.Background(), family, StageOutput{Stage: "check"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result.Accepted {
		t.Fatal("expected Accepted=false")
	}
	if len(result.Violations) != 3 {
		t.Fatalf("expected 3 violations, got %d", len(result.Violations))
	}
	wantAnnotations := []any{a1, nil, nil}
	if !reflect.DeepEqual(result.Annotations, wantAnnotations) {
		t.Fatalf("Annotations = %#v, want %#v", result.Annotations, wantAnnotations)
	}
	if len(result.Results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(result.Results))
	}
}

func TestRunResult_JSONExcludesAnnotations(t *testing.T) {
	result := RunResult{
		Accepted:    false,
		Violations:  []Violation{{Type: "one", Description: "first", Severity: "high"}},
		Annotations: []any{"local-only"},
	}

	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal RunResult: %v", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("unmarshal RunResult payload: %v", err)
	}

	if _, ok := fields["Annotations"]; ok {
		t.Fatalf("payload contains Annotations key: %s", payload)
	}
	if _, ok := fields["Accepted"]; !ok {
		t.Fatalf("payload missing Accepted key: %s", payload)
	}
	if _, ok := fields["Violations"]; !ok {
		t.Fatalf("payload missing Violations key: %s", payload)
	}
}

func TestGateRunner_MetricsCollectorReceivesResults(t *testing.T) {
	mc := NewMetricsCollector()

	g1 := &stubGate{
		name:  "gate-x",
		gtype: Deterministic,
		result: GateResult{
			Passed:   true,
			GateName: "gate-x",
		},
	}

	family := &stubFamily{
		name:  "metrics-family",
		stage: "test",
		gates: []Gate{g1},
	}

	runner := NewGateRunner(mc)
	_, err := runner.Run(context.Background(), family, StageOutput{Stage: "test"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// gate-x passed with no violations so it won't appear in the coverage
	// matrix (which only tracks violation types). Instead, verify via
	// Redundancy which tracks failures -- gate-x passed so redundancy=0.
	// The key proof is that Record was called: run a second evaluation with
	// a failing gate so we can confirm the collector has 2 cases.
	g2 := &stubGate{
		name:  "gate-y",
		gtype: Deterministic,
		result: GateResult{
			Passed:     false,
			GateName:   "gate-y",
			Violations: []Violation{{Type: "consistency", Description: "mismatch", Severity: "high"}},
		},
	}
	family2 := &stubFamily{
		name:  "metrics-family",
		stage: "test",
		gates: []Gate{g2},
	}
	_, err = runner.Run(context.Background(), family2, StageOutput{Stage: "test"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	gamma := mc.CoverageMatrix()
	if _, ok := gamma["gate-y"]; !ok {
		t.Error("expected gate-y in coverage matrix after recording")
	}
	_ = gamma // used above
}

func TestGateRunner_NilMetricsCollector(t *testing.T) {
	g1 := &stubGate{
		name:  "gate-safe",
		gtype: Deterministic,
		result: GateResult{
			Passed:   true,
			GateName: "gate-safe",
		},
	}

	family := &stubFamily{
		name:  "nil-metrics-family",
		stage: "deploy",
		gates: []Gate{g1},
	}

	runner := NewGateRunner(nil)
	result, err := runner.Run(context.Background(), family, StageOutput{Stage: "deploy"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Accepted {
		t.Error("expected Accepted=true")
	}
}

func TestGateRunner_ContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	g1 := &stubGate{
		name:  "gate-never",
		gtype: Deterministic,
		result: GateResult{
			Passed:   true,
			GateName: "gate-never",
		},
	}

	family := &stubFamily{
		name:  "cancel-family",
		stage: "build",
		gates: []Gate{g1},
	}

	runner := NewGateRunner(nil)
	_, err := runner.Run(ctx, family, StageOutput{Stage: "build"})
	if err == nil {
		t.Fatal("expected error from cancelled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got: %v", err)
	}
	if g1.called {
		t.Error("gate should not have been called after context cancellation")
	}
}

func TestGateRunner_GateError(t *testing.T) {
	g1 := &stubGate{
		name:  "gate-err",
		gtype: Stochastic,
		err:   errors.New("network timeout"),
	}

	family := &stubFamily{
		name:  "error-family",
		stage: "build",
		gates: []Gate{g1},
	}

	runner := NewGateRunner(nil)
	_, err := runner.Run(context.Background(), family, StageOutput{Stage: "build"})
	if err == nil {
		t.Fatal("expected error when gate returns error")
	}
	if !errors.Is(err, g1.err) {
		t.Errorf("expected wrapped gate error, got: %v", err)
	}
}

func TestGateRunner_EmptyFamily(t *testing.T) {
	family := &stubFamily{
		name:  "empty-family",
		stage: "build",
		gates: []Gate{},
	}

	runner := NewGateRunner(nil)
	result, err := runner.Run(context.Background(), family, StageOutput{Stage: "build"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Accepted {
		t.Error("expected Accepted=true for empty family (vacuously true)")
	}
	if len(result.Results) != 0 {
		t.Errorf("expected 0 results, got %d", len(result.Results))
	}
}

func TestMergeSelectsGateReason(t *testing.T) {
	var r = RunResult{Accepted: true}
	for i, tc := range []struct {
		result GateResult
		reason string
	}{
		{GateResult{Passed: true, Reason: "first pass"}, "first pass"},
		{GateResult{Passed: true, Reason: "second pass"}, "first pass"},
		{GateResult{Passed: false}, ""},
		{GateResult{Passed: false, Reason: "second rejection"}, ""},
	} {
		r.Merge(tc.result)
		if r.Reason != tc.reason || r.Results[i].Reason != tc.result.Reason {
			t.Fatalf("result %d: %+v", i, r)
		}
	}
	var rejected = RunResult{Accepted: true}
	rejected.Merge(GateResult{Passed: false, Reason: "first rejection"})
	rejected.Merge(GateResult{Passed: true, Reason: "pass"})
	if rejected.Reason != "first rejection" || rejected.Accepted {
		t.Fatalf("first rejection lost: %+v", rejected)
	}
}
