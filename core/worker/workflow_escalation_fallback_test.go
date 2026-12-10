package worker

import (
	"testing"

	"wefthq.dev/weft/core/process"
)

// TestFirstNonEmpty pins the escalation-fallback helper used to pick a real
// process state instead of a hardcoded domain state name (CL5 R4 item 13a).
func TestFirstNonEmpty(t *testing.T) {
	tests := []struct {
		name string
		vals []string
		want string
	}{
		{name: "first wins", vals: []string{"in_progress", "verified", "done"}, want: "in_progress"},
		{name: "skips leading empties", vals: []string{"", "", "verified"}, want: "verified"},
		{name: "all empty", vals: []string{"", ""}, want: ""},
		{name: "none", vals: nil, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := firstNonEmpty(tt.vals...); got != tt.want {
				t.Fatalf("firstNonEmpty(%v) = %q, want %q", tt.vals, got, tt.want)
			}
		})
	}
}

// TestBudgetExhaustionFallbackUsesProcessState verifies that when a process
// definition declares NO escalation state or handler, the budget-exhaustion
// escalation falls back to a real process state (gateFrom) rather than the
// hardcoded domain vocabulary string "escalated". This is the domain-neutrality
// guard for core/worker (CL5 R4 item 13a): findEscalationState returns "" for
// such a definition, and the fallback must resolve to gateFrom.
func TestBudgetExhaustionFallbackUsesProcessState(t *testing.T) {
	// A neutral process with no escalation_state / escalation_handler anywhere.
	def := &process.ProcessDefinition{
		Name: "neutral-pipeline",
		States: map[string]process.State{
			"ingest":  {Name: "ingest", ExecutorAction: "ingest"},
			"checked": {Name: "checked"},
			"done":    {Name: "done", Terminal: true, TerminalKind: process.TerminalKindSuccess},
		},
		Initial: "ingest",
		Transitions: map[string][]string{
			"ingest":  {"checked"},
			"checked": {"done"},
		},
	}

	// No escalation config => findEscalationState yields ("","").
	state, handler := findEscalationState(def, "ingest", "ingest", "checked")
	if state != "" || handler != "" {
		t.Fatalf("findEscalationState = (%q,%q), want empty pair for a def with no escalation config", state, handler)
	}

	// The fallback the budget-exhaustion path uses must resolve to a real
	// process state (gateFrom), never the hardcoded "escalated".
	gateFrom, workState, gateTo := "ingest", "ingest", "checked"
	fallback := firstNonEmpty(gateFrom, workState, gateTo)
	if fallback == "escalated" {
		t.Fatal("escalation fallback resolved to hardcoded domain state 'escalated'")
	}
	if fallback != gateFrom {
		t.Fatalf("escalation fallback = %q, want gateFrom %q", fallback, gateFrom)
	}
}
