package executor

import "errors"

// ConfirmedOutcomePrecedesLoss is the shared final-outcome precedence rule for
// RunnerRuntime and WorkflowRunner. Accepted completion, timeout and handled
// terminal outcomes cannot be replaced by a late lease loss. Unconfirmed terminal
// delivery and audit recovery also retain their classification and evidence;
// neither authorizes a secondary report. Call only after the runner has produced
// its final result: nil denotes accepted completion, not permission to execute.
// LeaseHandle separately latches report acceptance at the per-lease boundary.
func ConfirmedOutcomePrecedesLoss(err error) bool {
	var delivered *HandledRunError
	var unconfirmed *TerminalReportError
	var audit *GateEvaluationRecoveryError
	return err == nil || errors.Is(err, ErrExecutionTimeout) || errors.As(err, &audit) || errors.As(err, &unconfirmed) || errors.As(err, &delivered)
}
