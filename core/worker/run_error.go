package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"wefthq.dev/weft/core/executor"
)

// observeRunError is the run goroutine's boundary, including bootstrap errors
// which have no terminal observation. It never invents a terminal report.
func (w *WorkerLoop) observeRunError(ctx context.Context, lease *executor.TaskLease, err error, wait func(context.Context, time.Duration) bool) {
	if err == nil {
		return
	}
	slog.Error("worker run failed", "task_id", lease.TaskID, "run_id", lease.Run.RunID, "attempt", lease.Run.Attempt, "cause", err)
	var admission *RunAdmissionError
	if errors.As(err, &admission) {
		// Keep this capacity slot until the poll delay completes. Lease-loss wakeups
		// must not collapse an admission-refusal delay into immediate re-acquisition.
		wait(ctx, jitter(w.pollInterval))
	}
}

func (w *WorkerLoop) runCapturedTask(ctx context.Context, handle *LeaseHandle, lease *executor.TaskLease, stop func(error), wait func(context.Context, time.Duration) bool) {
	defer w.retireExecution(handle)
	err := w.runTask(handle.Context(), lease)
	w.observeRunError(ctx, lease, err, wait)
	stop(w.observeTerminalReport(lease.TaskID, err))
}
