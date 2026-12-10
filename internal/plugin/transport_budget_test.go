package plugin

import "context"

// controlledBudgetContext keeps parent cancellation but advances budget expiry
// only when the test crosses the withholding barrier. No wall-clock timer runs.
type controlledBudgetContext struct{ context.Context }

// Hide the underlying cancelCtx fast path so derived contexts observe our Err
// (DeadlineExceeded), rather than the CancelCauseFunc's internal Canceled error.
// Callers restore any fixture values outside this wrapper.
func (c controlledBudgetContext) Value(any) any { return nil }

func (c controlledBudgetContext) Err() error {
	if context.Cause(c.Context) == context.DeadlineExceeded {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}
