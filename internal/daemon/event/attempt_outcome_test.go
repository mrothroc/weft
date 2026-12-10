package event

import (
	"context"
	"errors"
	"testing"
	"time"

	coreexec "wefthq.dev/weft/core/executor"
)

type unsubmittedReport struct{}

func (unsubmittedReport) Error() string                   { return "local admission rejected" }
func (unsubmittedReport) TerminalReportUnsubmitted() bool { return true }

func TestAttemptOutcome_DeliveryPrecedesCancellation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		receipt coreexec.TerminalReceipt
		err     error
		want    AttemptEnd
	}{
		{"confirmed_then_cancelled", coreexec.TerminalReceipt{Kind: coreexec.TerminalReportComplete, Attempted: true, Confirmed: true}, context.Canceled, AttemptResolved},
		{"unknown_wraps_cancelled", coreexec.TerminalReceipt{Kind: coreexec.TerminalReportComplete, Attempted: true}, &coreexec.TerminalReportError{Report: coreexec.TerminalReportComplete, Err: context.Canceled}, AttemptUnknown},
		{"audit_wraps_deadline", coreexec.TerminalReceipt{}, &coreexec.GateEvaluationRecoveryError{Err: context.DeadlineExceeded}, AttemptRecovery},
		{"definite_unsubmitted", coreexec.TerminalReceipt{}, unsubmittedReport{}, AttemptRejected},
		{"cancelled_before_submission", coreexec.TerminalReceipt{}, context.Canceled, AttemptCancelled},
		{"parent_deadline", coreexec.TerminalReceipt{}, context.DeadlineExceeded, AttemptCancelled},
		{"selected_but_unsubmitted_deadline", coreexec.TerminalReceipt{Kind: coreexec.TerminalReportComplete}, context.DeadlineExceeded, AttemptRejected},
		{"generic_not_confirmation", coreexec.TerminalReceipt{}, errors.New("transport error"), AttemptUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OutcomeFromReceipt(tc.receipt, tc.err); got.End != tc.want {
				t.Fatalf("got %+v want %s", got, tc.want)
			}
		})
	}
}
func TestAttemptAdmission_SealExcludesLatePreparation(t *testing.T) {
	a := &AttemptAdmission{}
	if a.Seal() {
		t.Fatal("unprepared admission reported ready")
	}
	if _, err := a.Prepare(context.Background(), coreexec.PreparedOutcome{}, time.Time{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("late preparation admitted: %v", err)
	}
}
