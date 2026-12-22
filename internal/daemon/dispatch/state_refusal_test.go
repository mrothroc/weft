package dispatch

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

func TestStateRefusalOutcome(t *testing.T) {
	out := DispatchOutcome{Placement: "adhoc", TaskID: "task", Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Attempted: true, Confirmed: true, Kind: executor.TerminalReportFail}}}
	refused := &executor.ProgressReportError{Outcome: executor.ProgressReportRefused, Err: errors.New("entry rejected")}
	state := &executor.SinkDeliveryError{Kind: "state_ack", Err: refused}
	unavailable := &executor.SinkDeliveryError{Kind: "state_ack", Err: &executor.ProgressReportError{Outcome: executor.ProgressReportUnavailable, Err: errors.New("report_refused")}}
	for _, tc := range []struct {
		name  string
		cause error
		want  string
		code  int
	}{
		{"state", state, "refused", 2},
		{"unavailable", unavailable, "failed", 5},
		{"unrelated refusal", errors.Join(unavailable, refused), "failed", 5},
		{"progress", &executor.SinkDeliveryError{Kind: "progress", Err: refused}, "failed", 5},
		{"cleanup", errors.Join(state, errors.New("cleanup failed")), "infrastructure_error", 2},
		{"recovery", errors.Join(state, &executor.RunStateRecoveryError{Err: errors.New("recovery")}), "recovery_required", 7},
		{"terminal", &executor.TerminalReportError{Report: executor.TerminalReportFail, Err: state}, "delivery_unconfirmed", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := errors.Join(&executor.HandledRunError{Reason: "failed"}, tc.cause)
			if name, code := ClassifyOutcome(out, err); name != tc.want || code != tc.code {
				t.Fatalf("got %s/%d, want %s/%d", name, code, tc.want, tc.code)
			}
		})
	}

	t.Run("earlier gate", func(t *testing.T) {
		out.Observation.Events = []executor.EventReceipt{{
			Accepted: true,
			Event:    &executor.RunEvent{Kind: "gate_evaluation", Payload: []byte(`{"policy_action":"fail"}`)},
		}}
		handled := &executor.HandledRunError{Reason: "failed"}
		if name, code := ClassifyOutcome(out, handled); name != "gate_refused" || code != 1 {
			t.Fatalf("gate failure = %s/%d", name, code)
		}
		if name, code := ClassifyOutcome(out, errors.Join(handled, state)); name != "refused" || code != 2 {
			t.Fatalf("later state refusal = %s/%d", name, code)
		}
	})
}
