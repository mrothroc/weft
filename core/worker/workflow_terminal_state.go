package worker

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/internal/boundedtext"
)

// prepareTerminalRunState uses the current run copy and its sink-backed port.
// The physical writer owns closure and rejects stale acquisition/CAS mutations.
func (w *WorkflowRunner) prepareTerminalRunState(ctx context.Context, lease *executor.TaskLease, request executor.Finalization) error {
	payload := request.Payload
	if w.runStates == nil {
		return nil
	}
	prepare := func() error {
		binding, err := w.runStates.ExecutionContext(ctx)
		if err != nil {
			return err
		}
		if !binding.Run.Equal(lease.Run) || binding.ExecutionID != lease.ExecutionID || binding.Subject.TaskRef != lease.TaskID {
			return executor.ErrContinuityBindingMismatch
		}
		state, err := w.runStates.Load(ctx, binding.Run.RunID)
		// An absent record has no open visit to close, even if a visit was
		// written earlier. Preserve the original typed terminal outcome.
		if errors.Is(err, executor.ErrRunStateNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var open uint64
		for i, visit := range state.StageVisits {
			if visit.Status == "in_flight" {
				if i != len(state.StageVisits)-1 {
					return errors.New("earlier unsettled visit requires inspection")
				}
				open = visit.Number
			}
		}
		if open == 0 {
			return nil
		}
		reason := "stage interrupted before " + string(payload.Kind) + " delivery"
		message, truncated := "", false
		if payload.Kind == executor.TerminalReportEscalate && payload.Event.Reason != "" {
			reason = payload.Event.Reason
			message = payload.Event.Question
			message, truncated = executor.NormalizeFailureMessage(message)
		} else if payload.Kind == executor.TerminalReportFail && payload.Reason != "" {
			reason = payload.Reason
			if len(reason) > executor.RunStateTerminationReasonLimit {
				message, truncated = executor.NormalizeFailureMessage(reason)
				reason = "ENGINE_EXECUTION_FAILED"
			}
		}
		var engineExit string
		if diagnostic := request.Diagnostic; diagnostic != nil {
			message, truncated = diagnostic.Message, diagnostic.MessageTruncated
			if payload.Kind == executor.TerminalReportFail && payload.Reason != "" && executor.IsEngineExitReason(diagnostic.Reason) {
				if lease.CaptureStageRecovery {
					engineExit = diagnostic.Reason
				}
				reason, _ = boundedtext.Normalize(payload.Reason, executor.RunStateTerminationReasonLimit)
			} else {
				reason = diagnostic.Reason
			}
		}
		_, err = w.runStates.Apply(ctx, state.Revision, executor.RunStateMutation{Kind: "prepare_terminal", Visit: open, Termination: &executor.RunStateTermination{EngineExit: engineExit, Kind: payload.Kind, Reason: reason, Message: message, MessageTruncated: truncated}})
		return err
	}
	if err := prepare(); err != nil {
		return &executor.RunStateRecoveryError{Err: err}
	}
	return nil
}
