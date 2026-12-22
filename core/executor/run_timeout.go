package executor

import (
	"context"
	"errors"
	"time"
)

// RunTimeoutReason identifies expiry of the whole invocation, including gates.
const RunTimeoutReason = "RUN_TIMEOUT"

type runBudgetKey struct{}
type runBudget struct {
	authority context.Context
	deadline  time.Time
}

var errRunDeadline = errors.New("run deadline exceeded")

// WithRunTimeout bounds ordinary work. The caller retains the lease context
// for renewal, post-launch observation and delivery of the selected outcome.
func WithRunTimeout(ctx context.Context, duration time.Duration) (context.Context, context.CancelFunc) {
	b := &runBudget{authority: ctx, deadline: time.Now().Add(duration)}
	return context.WithDeadlineCause(context.WithValue(ctx, runBudgetKey{}, b), b.deadline, errRunDeadline)
}

func budgetFrom(ctx context.Context) *runBudget {
	b, _ := ctx.Value(runBudgetKey{}).(*runBudget)
	return b
}

// RunDeadlineExceeded also checks the absolute boundary in case delivery
// of the timer callback is delayed. Cancellation by the owner stays distinct.
func RunDeadlineExceeded(ctx context.Context) bool {
	b := budgetFrom(ctx)
	return b != nil && b.authority.Err() == nil && (context.Cause(ctx) == errRunDeadline || !time.Now().Before(b.deadline))
}

func (f *RunFinalizer) deadlineFailure() Finalization {
	fact, cause := f.processDrain.causes()
	reason := RunTimeoutReason
	var accepted error = &HandledRunError{Reason: reason}
	if fact.TimedOut {
		reason = ExecutionTimeoutReason
		accepted = &ExecutionTimeoutError{Timeout: fact.EffectiveTimeout}
	}
	if cause != nil {
		accepted = &ExecutionFailureError{Reason: reason, Message: "process evidence requires inspection", InspectionRequired: true, Err: errors.Join(accepted, cause)}
	}
	unknown := f.processDrain.Unknown()
	return Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: reason}, AcceptedResult: accepted, InspectionRequired: unknown || !fact.TimedOut, RetainCheckpoint: unknown, managedTimeoutInspection: fact.TimedOut}
}
