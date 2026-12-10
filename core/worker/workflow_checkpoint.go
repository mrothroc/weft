package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

const completionCheckpointVersion = 1

type completionCheckpoint struct {
	Version       int   `json:"version"`
	EvaluatedPass *bool `json:"evaluated_pass"`
}

type workflowCheckpointOutput struct {
	WorkflowGateInput
	CompletionEvidence completionCheckpoint `json:"completion_evidence"`
}

// restoreCompletionCheckpoint separates checkpoint metadata from the gate
// invocation input. Preserve the artifact's raw bytes because invocation
// identity hashes the original serialized gate input.
func restoreCompletionCheckpoint(cp *executor.GateCheckpoint) (protected, evaluatedPass bool, input json.RawMessage, err error) {
	var saved struct {
		WorkflowGateInput
		Artifact           json.RawMessage `json:"artifact"`
		CompletionEvidence json.RawMessage `json:"completion_evidence"`
	}
	if err := json.Unmarshal(cp.StageOutput, &saved); err != nil {
		return false, false, cp.StageOutput, nil // historical flat stage output
	}
	workflow := saved.Root != "" && saved.TaskID == cp.TaskID
	if !workflow && saved.CompletionEvidence == nil {
		return false, false, cp.StageOutput, nil
	}
	var evidence completionCheckpoint
	if !workflow || json.Unmarshal(saved.CompletionEvidence, &evidence) != nil ||
		evidence.Version != completionCheckpointVersion || evidence.EvaluatedPass == nil {
		return false, false, nil, &executor.RunStateRecoveryError{Err: errors.New("workflow checkpoint cannot establish completion evidence")}
	}
	if saved.Artifact != nil {
		saved.WorkflowGateInput.Artifact = saved.Artifact
	}
	raw, err := json.Marshal(saved.WorkflowGateInput)
	if err != nil {
		return false, false, nil, &executor.RunStateRecoveryError{Err: err}
	}
	return true, *evidence.EvaluatedPass, raw, nil
}

// SetCheckpointStore attaches an optional CheckpointStore to the WorkflowRunner.
// When set, gate pipeline state is persisted after each gate pass in runWorkStage,
// enabling durable resume after crashes. Must be called before RunWorkflow.
func (w *WorkflowRunner) SetCheckpointStore(store executor.CheckpointStore) {
	w.checkpointStore = store
}

// saveWorkflowCheckpoint persists the current gate pipeline state for a workflow stage.
// passedGates contains the results of gates that have passed so far.
// gateNames is the full ordered list of gates being evaluated at this stage.
// Errors are logged but not propagated — checkpointing is best-effort. The
// result is consulted only where identity must be persisted before dispatch.
func (w *WorkflowRunner) saveWorkflowCheckpoint(
	ctx context.Context,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	passedGates []gate.GateResult,
	output gate.StageOutput,
	retryCount int,
	gateNames []string,
) bool {
	if w.checkpointStore == nil || executor.LeaseLossFromContext(ctx) != nil {
		return false
	}

	wsPath := ""
	if workspace != nil {
		wsPath = workspace.RootDir
	}

	// When a workspace dehydrator is configured (e.g. a cloud worker whose
	// local filesystem does not survive container replacement), upload the
	// workspace to durable storage and record the returned URI on the
	// checkpoint so a later resume can rehydrate it. Best-effort: a
	// dehydration failure logs and proceeds with an empty URI rather than
	// failing the checkpoint — local-path resume still works while the
	// process lives.
	workspaceURI := ""
	if w.workspaceDehydrator != nil && wsPath != "" {
		uri, err := w.workspaceDehydrator.Dehydrate(ctx, lease.TaskID, wsPath)
		if err != nil {
			slog.Warn("workflow checkpoint: workspace dehydration failed, saving without workspace_uri",
				"task_id", lease.TaskID, "error", err)
		} else {
			workspaceURI = uri
		}
	}

	invocations := w.invocations.Pending()
	checkpointOutput := output.Data
	if input, ok := output.Data.(WorkflowGateInput); ok && w.completion != nil {
		checkpointOutput = workflowCheckpointOutput{
			WorkflowGateInput: input,
			CompletionEvidence: completionCheckpoint{
				Version: completionCheckpointVersion, EvaluatedPass: new(w.completion.evaluatedPass),
			},
		}
	}
	checkpoint := executor.BuildGateCheckpoint(executor.GateCheckpointParams{
		TaskID:          lease.TaskID,
		LeaseToken:      lease.LeaseToken,
		LeaseGeneration: lease.LeaseGeneration,
		ExecutionID:     lease.ExecutionID,
		WorkspacePath:   wsPath,
		WorkspaceURI:    workspaceURI,
		RequiredEngine:  lease.RequiredEngine,
		Model:           lease.Contract.Model,
		PassedGates:     passedGates,
		StageOutputData: checkpointOutput,
		RetryCount:      retryCount,
		GateNames:       gateNames,
		Invocations:     invocations,
	})
	if !executor.SaveWorkspaceCheckpointMetered(ctx, w.checkpointStore, checkpoint, w.workspaceRecovery) {
		return false
	}
	w.invocations.Acknowledge(invocations)
	return true
}
