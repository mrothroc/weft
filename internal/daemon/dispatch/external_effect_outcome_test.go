package dispatch

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
)

func TestExternalEffectOutcomeProjection(t *testing.T) {
	confirmed := DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Confirmed: true, Kind: executor.TerminalReportEscalate}}}
	for _, cause := range []error{&executor.ExternalEffectViolationError{}, &executor.ExternalEffectCheckError{}} {
		joined := errors.Join(&executor.HandledRunError{}, cause)
		if name, code := ClassifyOutcome(confirmed, joined); name != "escalated" || code != 3 {
			t.Fatalf("accepted effect outcome %s/%d", name, code)
		}
		if name, _ := ClassifyOutcome(confirmed, errors.Join(joined, errors.New("cleanup failure"))); name != "infrastructure_error" {
			t.Fatal("unrelated joined failure hidden")
		}
	}
	if name, code := ClassifyOutcome(DispatchOutcome{}, &executor.ExternalEffectRecoveryError{}); name != "recovery_required" || code != 7 {
		t.Fatalf("recovery %s/%d", name, code)
	}
}

func TestDispatchCompleteDeliveryOutcome(t *testing.T) {
	rejected := daemonproto.DecodeWorkerCompleteDeliveryError(daemonproto.EncodeWorkerCompleteRefusal("result_required"))
	for _, tt := range []struct {
		err  error
		name string
		code int
	}{
		{rejected, "refused", 2},
		{&executor.TerminalReportError{Report: executor.TerminalReportComplete, Err: errors.New("reply was lost")}, "delivery_unconfirmed", 8},
	} {
		out := DispatchOutcome{Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{
			Kind: executor.TerminalReportComplete, Attempted: true, Err: tt.err,
		}}}
		name, code := ClassifyOutcome(out, tt.err)
		if name != tt.name || code != tt.code {
			t.Fatalf("Complete disposition = %s/%d, want %s/%d", name, code, tt.name, tt.code)
		}
	}
}
