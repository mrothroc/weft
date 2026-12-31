package executor

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// RunTimeoutReason identifies expiry of the whole invocation, including gates.
const RunTimeoutReason = "RUN_TIMEOUT"

type runBudgetKey struct{}
type runBudget struct {
	authority context.Context
	deadline  time.Time
	duration  time.Duration
}

var errRunDeadline = errors.New("run deadline exceeded")

// WithRunTimeout bounds ordinary work. The caller retains the lease context
// for renewal, post-launch observation and delivery of the selected outcome.
func WithRunTimeout(ctx context.Context, duration time.Duration) (context.Context, context.CancelFunc) {
	b := &runBudget{authority: ctx, duration: duration, deadline: time.Now().Add(duration)}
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

// GateRunBudgetReason identifies a gate that no longer fits in the live run.
const GateRunBudgetReason = "GATE_RUN_BUDGET_EXHAUSTED"

// GateRunBudgetError freezes the window at the check, before audit and cleanup.
type GateRunBudgetError struct {
	Gate                           string
	Effective, Required, Remaining time.Duration
}

func (e *GateRunBudgetError) Error() string {
	return fmt.Sprintf("gate %q requires %s, worker run has %s remaining", e.Gate, e.Required, e.Remaining)
}

// GateWindowFailure attributes a refused window only to the limiting clock.
// Pool workers and earlier caller deadlines have no adjustable run budget.
func GateWindowFailure(ctx context.Context, deadline time.Time, name string, required, remaining time.Duration) error {
	failure := &GateRunBudgetError{Gate: name, Required: required, Remaining: remaining}
	b := budgetFrom(ctx)
	current, ok := ctx.Deadline()
	if b != nil && ok && current.Equal(deadline) && b.deadline.Equal(deadline) && remaining > 0 && ctx.Err() == nil && b.authority.Err() == nil {
		if parent, ok := b.authority.Deadline(); !ok || parent.After(deadline) {
			failure.Effective = b.duration
			return failure
		}
	}
	return errors.New(failure.Error())
}

// AcceptedResult preserves the evidence through terminal outcome resolution.
func (e *GateRunBudgetError) AcceptedResult() error {
	return errors.Join(&HandledRunError{Reason: GateRunBudgetReason}, e)
}
