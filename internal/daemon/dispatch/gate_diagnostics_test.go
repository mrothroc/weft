package dispatch

import (
	"encoding/json"
	"slices"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

func TestDispatchOutcomeGateDiagnostics(t *testing.T) {
	record := executor.GateEvaluationRecord{
		GateName: "fixture", FromState: "work", ToState: "done", Attempt: 1,
		Outcome: executor.GateEvaluationOutcomeNotApplicable, PolicyAction: "continue", GateReason: "No applicable check.",
	}
	receipt := func(accepted bool, value executor.GateEvaluationRecord) executor.EventReceipt {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return executor.EventReceipt{Accepted: accepted, Event: &executor.RunEvent{Kind: "gate_evaluation", Payload: raw}}
	}
	retry := record
	retry.Attempt = 2
	unconfirmed := record
	unconfirmed.GateReason = "Unacknowledged audit."
	passed := record
	passed.Outcome, passed.Passed, passed.EvaluatedPass = executor.GateEvaluationOutcomePassed, true, new(true)
	inconsistent := record
	inconsistent.Passed = true
	out := DispatchOutcome{Observation: &worker.RunObservation{Events: []executor.EventReceipt{
		{Accepted: true, Event: &executor.RunEvent{Kind: "gate_evaluation", Payload: json.RawMessage("{")}},
		receipt(true, record),
		receipt(false, unconfirmed),
		receipt(true, passed),
		receipt(true, inconsistent),
		receipt(true, retry),
	}}}
	first := GateDiagnostic{
		GateName: "fixture", FromState: "work", ToState: "done", Attempt: 1,
		Outcome: "not_applicable", PolicyAction: "continue", Message: "No applicable check.",
	}
	second := first
	second.Attempt = 2
	if got := out.GateDiagnostics(); !slices.Equal(got, []GateDiagnostic{first, second}) {
		t.Fatalf("want only acknowledged skips in receipt order, got %+v", got)
	}
	if got := (DispatchOutcome{}).GateDiagnostics(); len(got) != 0 {
		t.Fatalf("absent observation yielded gate diagnostics: %+v", got)
	}
}
