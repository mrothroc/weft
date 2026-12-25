package executor

import (
	"errors"
	"fmt"
	"time"
)

// TerminalDrainBudget bounds each terminal write and checkpoint cleanup.
// Prepared workflow completion has at most three such intervals in total.
const TerminalDrainBudget = 5 * time.Second

// TerminalReportKind identifies a terminal operation submitted to TaskSource.
type TerminalReportKind string

const (
	TerminalReportComplete TerminalReportKind = "complete"
	TerminalReportFail     TerminalReportKind = "fail"
	TerminalReportEscalate TerminalReportKind = "escalate"
)

// TerminalReportError means acceptance of a terminal report was not confirmed.
// Err is the original reporter error; uncertain transport delivery does not
// prove that the backend made no write. Callers must preserve available recovery
// material and must not issue another terminal report in response to this error.
// Match this type before context errors, which may be wrapped by Err.
type TerminalReportError struct {
	Report TerminalReportKind
	Err    error
}

func (e *TerminalReportError) Error() string {
	return fmt.Sprintf("terminal %s report refused: %v", e.Report, e.Err)
}
func (e *TerminalReportError) Unwrap() error { return e.Err }

// HandledRunError identifies a non-success outcome whose required terminal
// reports were accepted. It must not trigger secondary reporting. Execution
// timeouts retain their more specific ExecutionTimeoutError contract.
type HandledRunError struct{ Reason string }

func (e *HandledRunError) Error() string { return "handled run outcome: " + e.Reason }

// TerminalReportFailure distinguishes rejected local admission from an actual
// terminal submission. A bound source wraps actual attempts before returning.
func TerminalReportFailure(kind TerminalReportKind, err error) error {
	if err == nil {
		return nil
	}
	var report *TerminalReportError
	if errors.As(err, &report) {
		return err
	}
	if TerminalReportWasUnsubmitted(err) {
		return err
	}
	return &TerminalReportError{Report: kind, Err: err}
}

// TerminalReportWasUnsubmitted distinguishes definite non-delivery from a
// TerminalReportError, even when a later transport refusal is wrapped by it.
func TerminalReportWasUnsubmitted(err error) bool {
	var report *TerminalReportError
	var unsubmitted interface{ TerminalReportUnsubmitted() bool }
	return !errors.As(err, &report) && errors.As(err, &unsubmitted) && unsubmitted.TerminalReportUnsubmitted()
}

// TerminalReportRejection reports a verified provider refusal. Local admission
// and budget errors have no provider reason.
func TerminalReportRejection(err error) (string, bool) {
	var rejection interface{ TerminalReportRejectionReason() string }
	if TerminalReportWasUnsubmitted(err) && errors.As(err, &rejection) {
		return rejection.TerminalReportRejectionReason(), true
	}
	return "", false
}

// TerminalDeliveryBudgetExhausted is used when the delivery window closes
// without a possible provider write.
func TerminalDeliveryBudgetExhausted(taskID string) error {
	return &terminalDeliveryBudgetError{task: taskID}
}

type terminalDeliveryBudgetError struct{ task string }

func (e *terminalDeliveryBudgetError) Error() string {
	return fmt.Sprintf("terminal delivery budget exhausted for task %s", e.task)
}
func (*terminalDeliveryBudgetError) TerminalReportUnsubmitted() bool { return true }
