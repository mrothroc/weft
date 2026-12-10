package executor

import (
	"context"

	"wefthq.dev/weft/core/gate"
)

// SetCheckpointStore attaches an optional CheckpointStore to the runtime.
// When set, gate pipeline state is persisted after each gate pass, enabling
// durable resume after crashes. Must be called before Run.
func (r *RunnerRuntime) SetCheckpointStore(store CheckpointStore) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checkpointStore = store
}

// saveCheckpoint persists the current gate pipeline state. Errors are logged
// but not propagated — checkpointing is best-effort and must not fail the task.
// The result is consulted only where identity must be persisted before a
// gate dispatch.
func (r *RunnerRuntime) saveCheckpoint(ctx context.Context, output gate.StageOutput) bool {
	if CheckRunAuthority(ctx, nil) != nil {
		return false
	}
	r.mu.RLock()
	store := r.checkpointStore
	r.mu.RUnlock()

	if store == nil {
		return false
	}

	// Collect passed gate results from history.
	r.mu.RLock()
	var passedGates []gate.GateResult
	for _, run := range r.gateHistory {
		for _, gr := range run.Results {
			if gr.PermitsAdvance() {
				passedGates = append(passedGates, gr)
			}
		}
	}
	retryCount := r.revisionBudget.Used()
	wsPath := ""
	if r.workspace != nil {
		wsPath = r.workspace.RootDir
	}
	r.mu.RUnlock()

	invocations := r.invocations.Pending()
	checkpoint := BuildGateCheckpoint(GateCheckpointParams{
		TaskID:          r.lease.TaskID,
		LeaseToken:      r.lease.LeaseToken,
		LeaseGeneration: r.lease.LeaseGeneration,
		ExecutionID:     r.lease.ExecutionID,
		WorkspacePath:   wsPath,
		RequiredEngine:  r.lease.RequiredEngine,
		Model:           r.lease.Contract.Model,
		PassedGates:     passedGates,
		StageOutputData: output.Data,
		RetryCount:      retryCount,
		GateNames:       r.lease.Contract.GateNames,
		Invocations:     invocations,
	})
	if !SaveWorkspaceCheckpointMetered(ctx, store, checkpoint, r.workspaceRecovery) {
		return false
	}
	r.invocations.Acknowledge(invocations)
	return true
}
