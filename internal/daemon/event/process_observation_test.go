package event

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/execproc"
	coreexec "wefthq.dev/weft/core/executor"
)

func TestProcessObservationReceiptRecovery(t *testing.T) {
	for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded} {
		raw := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: sentinel}
		for _, err := range []error{raw, coreexec.ProcessObservationFailure(raw), fmt.Errorf("wrapped: %w", raw), errors.Join(sentinel, coreexec.ProcessObservationFailure(raw))} {
			for _, tc := range []struct {
				receipt coreexec.TerminalReceipt
				err     error
				want    AttemptEnd
			}{
				{coreexec.TerminalReceipt{}, err, AttemptRecovery},
				{coreexec.TerminalReceipt{Confirmed: true}, err, AttemptResolved},
				{coreexec.TerminalReceipt{}, errors.Join(unsubmittedReport{}, err), AttemptRejected},
				{coreexec.TerminalReceipt{Attempted: true}, &coreexec.TerminalReportError{Err: err}, AttemptUnknown},
			} {
				if got := OutcomeFromReceipt(tc.receipt, tc.err); got.End != tc.want || !errors.Is(got.Err, raw) {
					t.Errorf("receipt=%+v outcome=%s want=%s err=%v", tc.receipt, got.End, tc.want, got.Err)
				}
			}
		}
	}
}
