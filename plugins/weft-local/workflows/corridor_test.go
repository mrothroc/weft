package workflows

import (
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
)

// TestStockDesignCorridorIsUnique pins the stock graph's forward corridor from
// design to both later destinations a design run can use. The claimed ->
// needs_design claim-return edge must remain in the graph so a task claimed at
// the design stage can still reach design_ready, but it must not create a second
// forward route.
func TestStockDesignCorridorIsUnique(t *testing.T) {
	def, err := process.ParseProcessYAML(MustRead("software-engineering"))
	if err != nil {
		t.Fatalf("parse stock workflow: %v", err)
	}
	for _, tc := range []struct {
		name  string
		end   string
		state []string
	}{
		{
			name:  "ordinary approval path",
			end:   "ready_for_implementation",
			state: []string{"needs_design", "design_ready", "ready_for_implementation"},
		},
		{
			name:  "author continuation route",
			end:   "implement_design",
			state: []string{"needs_design", "design_ready", "design_resume", "design_claimed", "implement_design"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := worker.CompileWorkflowRange(def, worker.WorkflowRange{Entry: "needs_design", End: tc.end})
			if err != nil {
				t.Fatalf("stock range needs_design..%s: %v", tc.end, err)
			}
			if !reflect.DeepEqual(plan.States, tc.state) {
				t.Fatalf("corridor = %v, want %v", plan.States, tc.state)
			}
		})
	}
}

// TestStockDesignCorridorNegativeControls proves a malformed range keeps its
// typed refusal instead of panicking or silently selecting another corridor.
func TestStockDesignCorridorNegativeControls(t *testing.T) {
	def, err := process.ParseProcessYAML(MustRead("software-engineering"))
	if err != nil {
		t.Fatalf("parse stock workflow: %v", err)
	}
	for _, tc := range []struct {
		name   string
		entry  string
		end    string
		reason string
	}{
		{name: "inverted", entry: "implement_design", end: "needs_design", reason: "RANGE_INVERTED"},
		{name: "unknown entry", entry: "implement", end: "needs_design", reason: "RANGE_ENDPOINT_UNKNOWN"},
		{name: "unknown end", entry: "needs_design", end: "implement", reason: "RANGE_ENDPOINT_UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := worker.CompileWorkflowRange(def, worker.WorkflowRange{Entry: tc.entry, End: tc.end})
			var refusal *worker.RangeError
			if !errors.As(err, &refusal) || refusal.Reason != tc.reason {
				t.Fatalf("range %s..%s = %v, want %s", tc.entry, tc.end, err, tc.reason)
			}
		})
	}
}
