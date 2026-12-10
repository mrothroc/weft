package executor

import (
	"testing"

	"wefthq.dev/weft/internal/process"
)

func TestProcessState_UsesProcessDefinitionTransitions(t *testing.T) {
	def := processStateFixture()

	ps := ComputeProcessState("queued", def)

	if ps.CurrentState != "queued" {
		t.Errorf("current = %q, want %q", ps.CurrentState, "queued")
	}
	if !containsTransition(ps.AvailableTransitions, "running") {
		t.Error("queued should allow transition to running")
	}
	if !containsTransition(ps.AvailableTransitions, "aborted") {
		t.Error("queued should include universal transition to aborted")
	}
	if len(ps.GateRequirements) != 0 {
		t.Errorf("queued should have no gate requirements, got %d", len(ps.GateRequirements))
	}
}

func TestProcessState_UsesProcessDefinitionGateBindings(t *testing.T) {
	def := processStateFixture()

	ps := ComputeProcessState("running", def)

	if len(ps.GateRequirements) != 1 {
		t.Fatalf("running should have 1 gate requirement, got %d", len(ps.GateRequirements))
	}
	got := ps.GateRequirements[0]
	if got.TransitionFrom != "running" || got.TransitionTo != "checked" || got.GateType != "quality_gate" {
		t.Fatalf("gate requirement = %+v, want running -> checked via quality_gate", got)
	}
}

func TestProcessState_NilDefinition(t *testing.T) {
	ps := ComputeProcessState("waiting", nil)
	if ps.CurrentState != "waiting" {
		t.Errorf("current = %q, want %q", ps.CurrentState, "waiting")
	}
	if len(ps.AvailableTransitions) != 0 {
		t.Errorf("nil definition should have no transitions, got %d", len(ps.AvailableTransitions))
	}
	if len(ps.GateRequirements) != 0 {
		t.Errorf("nil definition should have no gate requirements, got %d", len(ps.GateRequirements))
	}
}

func processStateFixture() *process.ProcessDefinition {
	return &process.ProcessDefinition{
		States: map[string]process.State{
			"queued":   {Name: "queued"},
			"running":  {Name: "running"},
			"checked":  {Name: "checked"},
			"released": {Name: "released", Terminal: true},
			"aborted":  {Name: "aborted", Terminal: true},
		},
		Transitions: map[string][]string{
			"queued":  {"running"},
			"running": {"checked"},
			"checked": {"released"},
		},
		Universal: []string{"aborted"},
		GateBindings: []process.GateBinding{
			{From: "running", To: "checked", Gate: "quality_gate"},
		},
	}
}

func containsTransition(transitions []string, target string) bool {
	for _, t := range transitions {
		if t == target {
			return true
		}
	}
	return false
}
