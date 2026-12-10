package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

type taskLifecycleService struct {
	crud  CRUDStore
	ports LifecyclePorts
}

func (s *TaskService) taskLifecycle() taskLifecycleService {
	return taskLifecycleService{crud: s.deps.CRUD, ports: s.deps.Lifecycle}
}

func (s *TaskService) updateTaskLifecycle(ctx context.Context, taskID string, p taskLifecycleUpdate) (*model.Task, error) {
	return s.taskLifecycle().updateTaskLifecycle(ctx, taskID, p)
}

// BeginDispatchedWork joins the placement's existing fenced admission
// transaction. The run-entry record is status-neutral so the runner can still
// enter the workflow state selected for execution.
func (s *TaskService) BeginDispatchedWork(ctx context.Context, taskID, actor, acquisition string) error {
	return s.beginDispatchedWork(ctx, taskID, actor, acquisition, "")
}

// BeginPoolDispatchedWork records the status consumed by a claim acquired as
// part of pool admission. A run that takes over an existing claim passes empty.
func (s *TaskService) BeginPoolDispatchedWork(ctx context.Context, taskID, actor, executionID string, claimedFrom model.TaskStatus) error {
	return s.beginDispatchedWork(ctx, taskID, actor, poolRunEntry(executionID), claimedFrom)
}

func poolRunEntry(executionID string) string { return "pool:" + executionID }

func (s *TaskService) beginDispatchedWork(ctx context.Context, taskID, actor, acquisition string, claimedFrom model.TaskStatus) error {
	if s.inTransaction == nil || strings.TrimSpace(acquisition) == "" || strings.TrimSpace(actor) == "" {
		return fmt.Errorf("dispatch work entry requires a fenced acquisition: %w", model.ErrInvalid)
	}
	task, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		return err
	}
	if task.ClaimedBy == "" || !taskpolicy.CanOverrideClaimOwner(task.ClaimedBy, actor) {
		return fmt.Errorf("dispatch work entry requires the task claim: %w", model.ErrConflict)
	}
	_, err = s.mutateTask(ctx, taskID, taskMutation{
		kind: taskLifecycleMutation, expectedUpdatedAt: &task.UpdatedAt, reason: "dispatch run entry",
		policy: taskMutationPolicy{changedBy: actor, release: storage.ReleaseLifecycleIntent{RunEntry: acquisition, ClaimedFrom: claimedFrom}},
	})
	return err
}

func (s *TaskService) getTaskForLifecycle(ctx context.Context, taskID string) (*model.Task, error) {
	return s.taskLifecycle().getTaskForLifecycle(ctx, taskID)
}

func (l taskLifecycleService) updateTaskLifecycle(ctx context.Context, taskID string, p taskLifecycleUpdate) (*model.Task, error) {
	if l.ports.LifecycleStore == nil {
		return nil, fmt.Errorf("task lifecycle updates are unsupported by this store: %w", model.ErrInvalid)
	}
	if p.audit.WriteStatusHistory {
		store, ok := l.ports.LifecycleStore.(storage.AuditedTaskLifecycleStore)
		if !ok {
			return nil, fmt.Errorf("atomic lifecycle history is unsupported: %w", shared.ErrCapabilityUnavailable)
		}
		return store.UpdateTaskLifecycleWithAudit(ctx, taskID, p)
	}
	return l.ports.LifecycleStore.UpdateTaskLifecycle(ctx, taskID, p)
}

func (l taskLifecycleService) getTaskForLifecycle(ctx context.Context, taskID string) (*model.Task, error) {
	if l.ports.LifecycleStore != nil {
		return l.ports.LifecycleStore.GetTask(ctx, taskID)
	}
	return l.crud.Store.GetTask(ctx, taskID)
}

func statusOnlyLifecyclePatch(status model.TaskStatus, expectedUpdatedAt time.Time) taskLifecycleUpdate {
	return taskLifecycleUpdate{
		status:            &status,
		expectedUpdatedAt: &expectedUpdatedAt,
	}
}

func transitionLifecyclePatch(status, oldStatus model.TaskStatus, expectedUpdatedAt time.Time, claimedBy string, completedAtOverride *time.Time) taskLifecycleUpdate {
	patch := statusOnlyLifecyclePatch(status, expectedUpdatedAt)
	applyCompletionLifecycleEffect(&patch, status, oldStatus, completedAtOverride)
	applyClaimantLifecyclePatch(&patch, status, claimedBy)
	return patch
}

func completionLifecyclePatch(status model.TaskStatus, expectedUpdatedAt time.Time) taskLifecycleUpdate {
	patch := statusOnlyLifecyclePatch(status, expectedUpdatedAt)
	applyCompletionLifecycleFields(&patch, true, false, nil)
	return patch
}

func clearClaimPatch(status, oldStatus model.TaskStatus, expectedUpdatedAt time.Time) taskLifecycleUpdate {
	empty := ""
	var nilTime *time.Time
	patch := statusOnlyLifecyclePatch(status, expectedUpdatedAt)
	patch.claimedBy = &empty
	patch.claimedAt = &nilTime
	applyCompletionLifecycleEffect(&patch, status, oldStatus, nil)
	return patch
}

// applyCompletionLifecycleFields applies the completion lifecycle field effect
// from explicit enter/leave booleans. It is the single field-mutation core
// shared by the status-keyed applyCompletionLifecycleEffect and the batch
// ApplyStatusTransition path, which receives precomputed effect flags.
func applyCompletionLifecycleFields(patch *taskLifecycleUpdate, enteringCompleted, leavingCompleted bool, completedAtOverride *time.Time) {
	if enteringCompleted {
		completedAt := time.Now()
		if completedAtOverride != nil {
			completedAt = *completedAtOverride
		}
		completedAtPtr := &completedAt
		empty := ""
		var nilTime *time.Time
		patch.completedAt = &completedAtPtr
		patch.claimedBy = &empty
		patch.claimedAt = &nilTime
	} else if leavingCompleted {
		var nilTime *time.Time
		patch.completedAt = &nilTime
	}
}

func applyCompletionLifecycleEffect(patch *taskLifecycleUpdate, status, oldStatus model.TaskStatus, completedAtOverride *time.Time) {
	entering := status == model.TaskStatusCompleted && oldStatus != model.TaskStatusCompleted
	leaving := status != model.TaskStatusCompleted && oldStatus == model.TaskStatusCompleted
	applyCompletionLifecycleFields(patch, entering, leaving, completedAtOverride)
}

func applyClaimantLifecyclePatch(patch *taskLifecycleUpdate, status model.TaskStatus, claimedBy string) {
	claimant := strings.TrimSpace(claimedBy)
	if claimant == "" || (status != model.TaskStatusClaimed && status != model.TaskStatusInProgress) {
		return
	}
	now := time.Now()
	nowPtr := &now
	patch.claimedBy = &claimant
	patch.assignedTo = &claimant
	patch.claimedAt = &nowPtr
}

func (m taskMutation) lifecyclePatch(current *model.Task, expected time.Time) taskLifecycleUpdate {
	var patch taskLifecycleUpdate
	switch m.kind {
	case taskTransitionMutation, taskCombinedMutation:
		patch = transitionLifecyclePatch(m.status, current.Status, expected, m.claimedBy, m.completedAt)
	case taskClearClaimMutation, taskPauseMutation:
		patch = clearClaimPatch(m.status, current.Status, expected)
	case taskLifecycleMutation:
		patch = taskLifecycleUpdate{
			status: m.lifecycle.status, claimedBy: m.lifecycle.claimedBy,
			claimedAt: m.lifecycle.claimedAt, completedAt: m.lifecycle.completedAt,
			assignedTo: m.lifecycle.assignedTo, expectedUpdatedAt: &expected,
		}
		if patch.status != nil {
			var override *time.Time
			if patch.completedAt != nil {
				override = *patch.completedAt
			}
			applyCompletionLifecycleEffect(&patch, *patch.status, current.Status, override)
		}
	}
	if m.kind == taskPauseMutation && m.status != current.Status && !m.policy.skipAudit {
		actor := m.policy.changedBy
		if actor == "" {
			actor = model.SystemAgentID
		}
		patch.audit = storage.TaskLifecycleAudit{WriteStatusHistory: true, ChangedBy: actor, ChangeReason: &m.reason}
	}
	return patch
}
