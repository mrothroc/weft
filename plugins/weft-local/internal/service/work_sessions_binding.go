package service

import (
	"context"
	"fmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// BindWorkSessionExecution operates inside the caller's storage transaction.
// It follows only an explicit session reference, never a task's newest session.
func BindWorkSessionExecution(ctx context.Context, store storage.Store, id, taskID, root string, metadata map[string]string) (string, error) {
	if validator, ok := store.(storage.DispatchSessionExecutionValidator); ok {
		if err := validator.ValidateDispatchSessionExecution(ctx, id, taskID, root, metadata); err != nil {
			return "", err
		}
	}
	ws, err := store.GetWorkSession(ctx, id)
	if err != nil {
		return "", err
	}
	leaseRoot, scope := root, ws.RepoRoot
	if metadata["lease_queue_row_id"] != "" {
		leaseRoot = storage.CanonicalQueueRoot(root)
		scope = storage.QueueSessionRoot(leaseRoot, scope)
	}
	if ws.TaskID != taskID || !storage.LeaseRootAdmits(leaseRoot, scope) {
		return "", fmt.Errorf("work session binding mismatch: %w", model.ErrForbidden)
	}
	if ws.Status != model.WorkSessionStatusActive || (ws.Metadata["lease_execution_id"] != "" && ws.Metadata["lease_execution_id"] != metadata["lease_execution_id"]) {
		if ws.Status == model.WorkSessionStatusActive {
			_, err = store.EndWorkSession(ctx, id, model.EndWorkSession{Status: model.WorkSessionStatusRevoked, Metadata: map[string]string{"lease_loss_reason": "expired"}})
			if err != nil {
				return "", err
			}
		}
		lineage := map[string]string{}
		for k, v := range ws.Metadata {
			lineage[k] = v
		}
		// Preserve lineage, but a new active session has no terminal outcome.
		delete(lineage, "lease_loss_reason")
		delete(lineage, "terminal_reason")
		delete(lineage, "lease_loss_observed_at")
		for k, v := range metadata {
			lineage[k] = v
		}
		lineage["previous_work_session_id"] = id
		clone, err := store.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: ws.AgentID, TaskID: ws.TaskID, ReleaseID: ws.ReleaseID, RepoRoot: ws.RepoRoot, BaselineGitSHA: ws.BaselineGitSHA, DirtyTreeHash: ws.DirtyTreeHash, ExecutionSource: ws.ExecutionSource, Metadata: lineage})
		if err != nil {
			return "", err
		}
		return clone.ID, nil
	}
	binder, ok := store.(storage.WorkSessionMetadataMerger)
	if !ok {
		return "", &storage.UnsupportedCapabilityError{Capability: "work_session_metadata"}
	}
	if err = binder.MergeWorkSessionMetadata(ctx, id, metadata); err != nil {
		return "", err
	}
	return id, nil
}

// WorkSessionExecutionBinding identifies one acquired execution, independently
// of the task's current claimant. It also serves later normal finalization.
type WorkSessionExecutionBinding struct {
	TaskID, Root, WorkerID, ExecutionID, QueueRowID, LeaseID, LeaseGeneration string
}

// CloseWorkSessionExecution runs in the caller's transaction and preserves any
// different terminal outcome rather than rewriting recovery evidence.
func CloseWorkSessionExecution(ctx context.Context, store storage.Store, id string, binding WorkSessionExecutionBinding, status model.WorkSessionStatus, metadata map[string]string) error {
	ws, err := store.GetWorkSession(ctx, id)
	if err != nil {
		return err
	}
	boundRoot, rootPresent := ws.Metadata["lease_root"]
	leaseScope, scope := binding.Root, ws.RepoRoot
	if binding.QueueRowID != "" {
		leaseScope = storage.CanonicalQueueRoot(binding.Root)
		scope = storage.QueueSessionRoot(leaseScope, scope)
	}
	if binding.ExecutionID == "" || binding.WorkerID == "" || !rootPresent || boundRoot != binding.Root || binding.LeaseID == "" || ws.TaskID != binding.TaskID || !storage.LeaseRootAdmits(leaseScope, scope) || ws.Metadata["lease_execution_id"] != binding.ExecutionID || ws.Metadata["lease_worker_id"] != binding.WorkerID || ws.Metadata["lease_id"] != binding.LeaseID || ws.Metadata["lease_generation"] != binding.LeaseGeneration || (binding.QueueRowID != "" && ws.Metadata["lease_queue_row_id"] != binding.QueueRowID) {
		return fmt.Errorf("work session execution mismatch: %w", model.ErrForbidden)
	}
	if ws.Status != model.WorkSessionStatusActive {
		// Task cancellation has already committed this exact session's durable
		// disposition. Its worker acknowledgement observes the same cancellation
		// without replacing the task-service evidence or closing another session.
		if ws.Status == model.WorkSessionStatusCancelled && status == model.WorkSessionStatusCancelled && ws.Metadata["terminal_reason"] == "task_cancelled" && metadata["terminal_reason"] == "cancelled" && metadata["lease_loss_reason"] == string(executor.LeaseLossCancelled) {
			return nil
		}
		if ws.Status == status && ws.Metadata["lease_loss_reason"] == metadata["lease_loss_reason"] && ws.Metadata["terminal_reason"] == metadata["terminal_reason"] {
			return nil
		}
		return fmt.Errorf("work session already closed with another outcome: %w", model.ErrConflict)
	}
	_, err = store.EndWorkSession(ctx, id, model.EndWorkSession{Status: status, Metadata: metadata})
	return err
}
