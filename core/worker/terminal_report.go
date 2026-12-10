package worker

import (
	"errors"
	"log/slog"
	"wefthq.dev/weft/core/executor"
)

// TerminalReportRefusedHook observes a refused terminal report. Absent hooks and
// nil results keep polling; a non-nil result stops WorkerLoop.Run, which returns
// that exact error after draining in-flight tasks. Startup resume uses the same
// hook. The refusal is a value copy and includes the original reporter cause.
//
// The hook receives no reporter, checkpoint store, lease token or worker handle.
// It must not capture/use other capabilities to issue reports or delete recovery
// checkpoints. Core never reports or deletes in response to its result.
// Hooks may run concurrently: they must be concurrency-safe, return promptly,
// and must not call Run or setters reentrantly. No worker/store lock is held.
type TerminalReportRefusedHook func(taskID string, refusal executor.TerminalReportError) error

// SetTerminalReportRefusedHook configures the optional hook before Run. Nil
// restores default continued polling. Changing it concurrently with Run is invalid.
func (w *WorkerLoop) SetTerminalReportRefusedHook(hook TerminalReportRefusedHook) {
	w.terminalReportRefusedHook = hook
}

// SetTerminalRejectionObserver configures delivery of operator decisions for
// proven provider rejections. Configure it before Run.
func (w *WorkerLoop) SetTerminalRejectionObserver(observe func(taskID, reason string) error) {
	w.terminalRejectionObserver = observe
}

// observeTerminalReport is called once at either the task goroutine boundary or
// startup enumeration boundary, never in nested reporting helpers.
func (w *WorkerLoop) observeTerminalReport(taskID string, err error) error {
	if reason, rejected := executor.TerminalReportRejection(err); rejected {
		slog.Error("terminal report rejected", "task_id", taskID, "reason", reason)
		GlobalWorkerMetrics.TerminalReportRefusedTotal.Add(1)
		if w.terminalRejectionObserver == nil {
			return nil
		}
		if escalationErr := w.terminalRejectionObserver(taskID, reason); escalationErr != nil {
			return errors.Join(err, escalationErr)
		}
		return nil
	}
	var refusal *executor.TerminalReportError
	if !errors.As(err, &refusal) {
		var audit *executor.GateEvaluationRecoveryError
		if errors.As(err, &audit) {
			attrs := []any{"task_id", taskID, "reason", audit.Error()}
			var lost *executor.LeaseLostError
			if errors.As(audit, &lost) {
				attrs = append(attrs, "loss_reason", lost.Loss.Reason, "execution_id", lost.Loss.ExecutionID)
			}
			slog.Warn("gate evaluation audit refused", attrs...)
		}
		return nil
	}
	slog.Error("terminal report refused", "task_id", taskID, "report", refusal.Report, "error", refusal.Err)
	GlobalWorkerMetrics.TerminalReportRefusedTotal.Add(1)
	if w.terminalReportRefusedHook == nil {
		return nil
	}
	return w.terminalReportRefusedHook(taskID, *refusal)
}
