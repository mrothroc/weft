package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// RemoteLifecycleTarget is the lifecycle state observed from an external
// boundary such as cloud sync.
type RemoteLifecycleTarget struct {
	Status      model.TaskStatus
	Actor       string
	ClaimedAt   *time.Time
	CompletedAt *time.Time
	UpdatedAt   time.Time
}

// RemoteLifecycleMetadata records the sync context behind a remote lifecycle
// reconciliation.
type RemoteLifecycleMetadata struct {
	Source   string
	WorkerID string
	Reason   string
}

// RepairZombie is a coordinator-only escape hatch for malformed claimed rows
// created before lifecycle invariants were enforced.
func (s *TaskService) RepairZombie(ctx context.Context, taskID, agentID, reason string) (*model.Task, error) {
	if !taskpolicy.IsCoordinatorOverride(agentID) {
		return nil, fmt.Errorf("repair zombie task %s requires coordinator override: %w", taskID, model.ErrForbidden)
	}

	current, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		return nil, err
	}
	claimedZombie := current.Status == model.TaskStatusClaimed &&
		(strings.TrimSpace(current.ClaimedBy) == "" || current.ClaimedAt == nil)
	inProgressZombie := current.Status == model.TaskStatusInProgress &&
		strings.TrimSpace(current.ClaimedBy) == ""
	if !claimedZombie && !inProgressZombie {
		return current, nil
	}

	revertStatus := model.TaskStatusTodo
	if rp, rpErr := s.resolveProcessForTask(ctx, current); rpErr == nil && rp != nil {
		revertStatus = model.TaskStatus(rp.Definition.Initial)
	}
	expectedUA := current.UpdatedAt
	result, err := s.updateTaskLifecycle(ctx, taskID, clearClaimPatch(revertStatus, current.Status, expectedUA))
	if err != nil {
		return nil, err
	}

	_ = s.taskAuditor().logTransition(ctx, taskID, current.Status, revertStatus, agentID, reason)

	return result, nil
}

// ReconcileRemoteLifecycle applies externally observed lifecycle state through
// the coordinator-owned audit path.
func (s *TaskService) ReconcileRemoteLifecycle(ctx context.Context, taskID string, target RemoteLifecycleTarget, coordinator string, meta RemoteLifecycleMetadata) (*model.Task, error) {
	if !taskpolicy.IsCoordinatorOverride(coordinator) {
		return nil, fmt.Errorf("remote lifecycle reconciliation for task %s requires coordinator override: %w", taskID, model.ErrForbidden)
	}
	if target.Status == "" {
		return nil, fmt.Errorf("remote lifecycle reconciliation for task %s requires status: %w", taskID, model.ErrInvalid)
	}

	current, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if !s.isValidStatus(ctx, current, target.Status) {
		return nil, fmt.Errorf("invalid remote status %q for this project's process: %w", target.Status, model.ErrInvalid)
	}

	reason := strings.TrimSpace(meta.Reason)
	if reason == "" {
		reason = "remote lifecycle reconciliation"
	}
	if meta.Source != "" {
		reason = fmt.Sprintf("%s from %s", reason, meta.Source)
	}

	actor := strings.TrimSpace(target.Actor)
	synthesizedActor := false
	if (target.Status == model.TaskStatusClaimed || target.Status == model.TaskStatusInProgress || target.Status == model.TaskStatusCompleted) && actor == "" {
		workerID := strings.TrimSpace(meta.WorkerID)
		if workerID == "" {
			workerID = "unknown"
		}
		actor = "c2:" + workerID
		synthesizedActor = true
	}
	if actor != "" {
		reason = fmt.Sprintf("%s; remote_actor=%s", reason, actor)
	}
	if synthesizedActor {
		reason = fmt.Sprintf("%s; remote actor missing, synthesized from worker_id", reason)
	}

	claimTime := target.ClaimedAt
	if (target.Status == model.TaskStatusClaimed || target.Status == model.TaskStatusInProgress) && claimTime == nil {
		claimTime = fallbackRemoteLifecycleTime(target)
		reason = fmt.Sprintf("%s; claimed_at missing, synthesized from remote timestamp", reason)
	}
	completedTime := target.CompletedAt
	if target.Status == model.TaskStatusCompleted && completedTime == nil {
		completedTime = fallbackRemoteLifecycleTime(target)
		reason = fmt.Sprintf("%s; completed_at missing, synthesized from remote timestamp", reason)
	}

	empty := ""
	var nilTime *time.Time
	patch := taskLifecycleUpdate{
		status:            &target.Status,
		expectedUpdatedAt: &current.UpdatedAt,
	}
	switch target.Status {
	case model.TaskStatusClaimed, model.TaskStatusInProgress:
		patch.claimedBy = &actor
		patch.assignedTo = &actor
		patch.claimedAt = &claimTime
		patch.completedAt = &nilTime
	case model.TaskStatusCompleted:
		// Entering completed uses the shared completion lifecycle helper.
		applyCompletionLifecycleEffect(&patch, target.Status, current.Status, completedTime)
		if current.Status == model.TaskStatusCompleted {
			patch.claimedBy = &empty
			patch.claimedAt = &nilTime
			patch.completedAt = &completedTime
		}
	default:
		patch.claimedBy = &empty
		patch.claimedAt = &nilTime
		patch.completedAt = &nilTime
	}

	var recorded bool
	patch.audit = storage.TaskLifecycleAudit{ChangedBy: coordinator, ChangeReason: &reason, StatusHistoryRecorded: &recorded}
	result, err := s.updateTaskLifecycle(ctx, taskID, patch)
	if err != nil {
		return nil, err
	}

	if !recorded && target.Status != current.Status && s.deps.Audit.StatusLog != nil {
		if _, err := s.deps.Audit.StatusLog.CreateStatusTransition(ctx, model.CreateStatusTransition{
			TaskID:     taskID,
			FromStatus: string(current.Status),
			ToStatus:   string(target.Status),
			ChangedBy:  coordinator,
			Reason:     reason,
		}); err != nil {
			s.logger.Warn("failed to log remote status transition", "task_id", taskID, "from_status", current.Status, "to_status", target.Status, "error", err)
		}
	}

	return result, nil
}

func fallbackRemoteLifecycleTime(target RemoteLifecycleTarget) *time.Time {
	if !target.UpdatedAt.IsZero() {
		t := target.UpdatedAt
		return &t
	}
	now := time.Now()
	return &now
}
