package worker

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
)

// recordWorkflowGateError adds the audit before the caller returns its existing
// gate error to WorkerLoop. Reporting reasons and lifecycle ownership stay there.
func (w *WorkflowRunner) recordWorkflowGateError(ctx context.Context, lease *executor.TaskLease, from, to, name string, attempt int, cause error) error {
	var progress *executor.ProgressReportError
	if errors.As(cause, &progress) {
		return cause
	}
	if err := workerCancellationError(ctx, cause); err != nil {
		return err
	}
	record := evaluationRecord(lease, from, to, name, attempt)
	record.MarkError(cause)
	if err := w.recordEvaluation(ctx, record, cause); err != nil {
		return err
	}
	return nil
}
