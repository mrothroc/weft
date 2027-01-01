package executor

import (
	"context"
	"fmt"
)

// WorkflowStateReporter acknowledges entry of an opaque workflow state.
// From is empty only at run start; otherwise it identifies the traversed edge.
// WorkflowRunner requires this extension; flat RunnerRuntime does not use it.
type WorkflowStateReporter interface {
	EnterWorkflowState(ctx context.Context, token, from, state string) error
}

// ReportWorkflowState waits for acknowledgment before execution may advance.
// Missing support and unknown failures are unavailable, never implicit success.
func ReportWorkflowState(ctx context.Context, source TaskSource, token, from, state string) (result error) {
	ctx, finish := terminalCall(ctx, "state")
	defer func() { finish(result) }()
	if loss := LeaseLossFromContext(ctx); loss != nil {
		return loss
	}
	if err := terminalContextError(ctx); err != nil {
		if loss := leaseLossCause(ctx, err); loss != nil {
			return loss
		}
		return err
	}
	reporter, ok := source.(WorkflowStateReporter)
	var err error
	if !ok {
		err = fmt.Errorf("workflow state reporter unavailable")
	} else {
		err = reporter.EnterWorkflowState(ctx, token, from, state)
	}
	if err = NormalizeProgressReportError(ctx, err); err != nil {
		return fmt.Errorf("workflow_state %q: %w", state, err)
	}
	return nil
}
