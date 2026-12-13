package dispatch

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

func TestEnvironmentProblemOutcome(t *testing.T) {
	out := DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportFail, Attempted: true, Confirmed: true}}}
	handled := &executor.HandledRunError{Reason: "ENVIRONMENT_PROBLEM"}
	if name, code := ClassifyOutcome(out, handled); name != "environment_problem" || code != 5 {
		t.Errorf("confirmed report: %s/%d", name, code)
	}
	if d := DiagnoseAdhoc(out, handled); d == nil || d.ReasonCode != handled.Reason || d.NextStep == "" {
		t.Errorf("missing report remedy: %+v", d)
	}
	if name, _ := ClassifyOutcome(out, errors.Join(handled, errors.New("cleanup"))); name != "infrastructure_error" {
		t.Error(name)
	}
	if name, _ := ClassifyOutcome(out, &executor.HandledRunError{Reason: "ENGINE_CRASH"}); name != "failed" {
		t.Error(name)
	}
	out.Observation.Terminal.Confirmed = false
	if name, _ := ClassifyOutcome(out, handled); name != "delivery_unconfirmed" {
		t.Error(name)
	}
}
