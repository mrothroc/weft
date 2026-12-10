package worker

import (
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/process"
)

func TestWorkflowRangeGrammar(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, tc := range []struct{ token, reason string }{
		{"alpha", "RANGE_SYNTAX_INVALID"}, {"..beta", "RANGE_SYNTAX_INVALID"}, {"alpha..", "RANGE_SYNTAX_INVALID"}, {"alpha..alpha", "RANGE_SAME_ENDPOINT"}, {"alpha..beta..gamma", "RANGE_SYNTAX_INVALID"}, {" alpha..beta", "RANGE_SYNTAX_INVALID"},
	} {
		t.Run(tc.token, func(t *testing.T) {
			_, err := ParseWorkflowRange(tc.token)
			var r *RangeError
			if !errors.As(err, &r) || r.Reason != tc.reason {
				t.Fatalf("got %v; want %s", err, tc.reason)
			}
		})
	}
}

func TestWorkflowRangeDiagnosticNamesActiveDefinition(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	def := &process.ProcessDefinition{Name: "opaque-active", Initial: "alpha", States: map[string]process.State{"alpha": {Name: "alpha"}, "omega": {Name: "omega"}}, Transitions: map[string][]string{"alpha": {"omega"}}}
	_, err := CompileWorkflowRange(def, WorkflowRange{Entry: "alias", End: "omega"})
	var refusal *RangeError
	if !errors.As(err, &refusal) || refusal.ProcessName != "opaque-active" {
		t.Fatalf("missing active definition identity: %v", err)
	}
	if !reflect.DeepEqual(refusal.ValidStates, []string{"alpha", "omega"}) {
		t.Fatalf("valid states=%v", refusal.ValidStates)
	}
}

func TestWorkflowRangeExecutionBoundaryPolicy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, tc := range []struct {
		name        string
		middle, end process.State
		reason      string
	}{
		{name: "work corridor"},
		{name: "interior terminal", middle: process.State{Terminal: true}, reason: "RANGE_NOT_CONTIGUOUS"},
		{name: "interior handler", middle: process.State{EscalationHandler: "notify"}, reason: "RANGE_NOT_CONTIGUOUS"},
		{name: "terminal arrival boundary", end: process.State{Terminal: true}},
		{name: "handler arrival boundary", end: process.State{EscalationHandler: "notify"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := &process.ProcessDefinition{Name: "opaque", Initial: "alpha", States: map[string]process.State{"alpha": {}, "beta": tc.middle, "omega": tc.end}, Transitions: map[string][]string{"alpha": {"beta"}, "beta": {"omega"}}}
			requested := WorkflowRange{Entry: "alpha", End: "omega"}
			plan, err := CompileWorkflowRange(def, requested)
			if tc.reason != "" {
				var refusal *RangeError
				if !errors.As(err, &refusal) || refusal.Reason != tc.reason {
					t.Fatalf("got %v; want %s", err, tc.reason)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan.Range != requested || !reflect.DeepEqual(plan.States, []string{"alpha", "beta", "omega"}) || !reflect.DeepEqual(plan.ValidStates, []string{"alpha", "beta", "omega"}) {
				t.Fatalf("worker plan=%+v", plan)
			}
		})
	}
}

func TestWorkflowRangeRequiresWorkflow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	_, err := CompileWorkflowRange(nil, WorkflowRange{Entry: "alpha", End: "omega"})
	var refusal *RangeError
	if !errors.As(err, &refusal) || refusal.Reason != "RANGE_WORKFLOW_REQUIRED" {
		t.Fatalf("got %v; want workflow required", err)
	}
}
