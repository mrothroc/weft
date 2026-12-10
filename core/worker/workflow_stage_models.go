package worker

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func (w *WorkflowRunner) workflowCursor(lease *executor.TaskLease, def *process.ProcessDefinition) (string, string, error) {
	return resolveWorkflowCursor(def, lease.TaskID, lease.Workflow.StartState, w.rangeTarget(lease.Workflow.TargetState))
}

// resolveWorkflowCursor fills absent bounds and validates the mapped entry and
// admitted arrival boundary.
func resolveWorkflowCursor(def *process.ProcessDefinition, taskID, start, target string) (string, string, error) {
	if start == "" {
		start = def.Initial
	}
	if err := refuseUnknownWorkflowState(taskID, def, start, "start"); err != nil {
		return "", "", err
	}
	if target == "" {
		target = findFirstTerminal(def)
		if target == "" {
			return "", "", fmt.Errorf("process %q has no terminal state", def.Name)
		}
	}
	if err := refuseUnknownWorkflowState(taskID, def, target, "target"); err != nil {
		return "", "", err
	}
	return start, target, nil
}

// checkStageModels supplies the bound baseline to the shared model policy.
// A configuration refusal selects one Fail through this run's finalizer, so
// standalone callers and the shared seam retain the same typed cause.
func (w *WorkflowRunner) checkStageModels(ctx context.Context, lease *executor.TaskLease, def *process.ProcessDefinition) error {
	start, end, err := w.workflowCursor(lease, def)
	if err != nil {
		return err
	}
	profile := w.placementProfile
	if profile == (executor.PlacementExecutionProfile{}) {
		profile, _ = executor.BuiltinPlacementExecutionProfile("pool")
	}
	if err := executor.CheckStageModelsWithProfile(profile, def, start, end, *lease); err != nil {
		message, truncated := executor.NormalizeFailureMessage(err.Error())
		return w.finalizer.Finalize(ctx, executor.Finalization{
			Payload:            executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: err.Error()},
			Diagnostic:         &executor.FailureDiagnostic{Reason: executor.StageModelRequired, Message: message, MessageTruncated: truncated},
			AcceptedResult:     errors.Join(&executor.HandledRunError{Reason: err.Error()}, err),
			CleanupErrorsFatal: true,
		})
	}
	return nil
}
