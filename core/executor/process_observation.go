package executor

import (
	"context"
	"errors"
)

// FinalizeProcessObservation selects inspection for a host process-proof failure.
// Both runners supply only their existing event metadata builder; this function
// owns the trusted diagnostic, accepted cause and single finalizer submission.
// Unrelated errors are left to the caller's ordinary policy. Actual execution
// timeout and external-effect recovery must be classified by the caller first.
func FinalizeProcessObservation(ctx context.Context, finalizer *RunFinalizer, err error, buildEvent func(*ExecutionFailureError) (EscalationEvent, error)) (bool, error) {
	failure := ProcessObservationFailure(err)
	if failure == nil {
		return false, nil
	}
	if loss := finalizer.Check(ctx, err); loss != nil {
		return true, loss
	}
	diagnostic := failure.Diagnostic()
	payload := TerminalPayload{Kind: TerminalReportFail, Reason: failure.Error()}
	if finalizer.config.Lease.Workflow != nil {
		event, buildErr := buildEvent(failure)
		if buildErr != nil {
			finalizer.mu.Lock()
			ws := finalizer.workspace
			finalizer.mu.Unlock()
			root := ""
			if ws != nil {
				root = ws.RootDir
			}
			return true, &WorkspaceResultRecoveryError{RootDir: root, Err: errors.Join(failure, buildErr)}
		}
		event.Reason, event.Question = failure.Reason, failure.Message
		event.Diagnostic = &diagnostic
		payload = TerminalPayload{Kind: TerminalReportEscalate, Event: event}
	}
	result := finalizer.Finalize(ctx, Finalization{Payload: payload, Diagnostic: &diagnostic, InspectionRequired: true, AcceptedResult: errors.Join(&HandledRunError{Reason: failure.Reason}, failure)})
	// A refused/unknown report is still primary, with the original proof available
	// for inspection. An accepted result already contains this exact failure.
	if !errors.Is(result, failure) {
		result = errors.Join(result, failure)
	}
	return true, result
}

func (r *RunnerRuntime) finalizeProcessObservation(ctx context.Context, err error) (bool, error) {
	return FinalizeProcessObservation(ctx, r.finalizer, err, func(failure *ExecutionFailureError) (EscalationEvent, error) {
		r.transition(StateReport)
		return r.buildEscalationEvent(ctx, failure.Reason), nil
	})
}
