package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// ClaimForCompletionLock requires the lock's ambient transaction and makes the
// otherwise best-effort claim audit mandatory for this admission ceremony.
func (s *TaskService) ClaimForCompletionLock(ctx context.Context, taskID, agentID string, opts ...ClaimOption) (*model.Task, error) {
	if s.inTransaction == nil {
		return nil, errors.New("completion-lock claim requires transaction")
	}
	copy := *s
	var auditErr error
	copy.deps.Audit.WorkLog = lockClaimWorkLog{s.deps.Audit.WorkLog, &auditErr}
	copy.deps.Audit.StatusLog = lockClaimStatusLog{s.deps.Audit.StatusLog, &auditErr}
	task, err := copy.Claim(ctx, taskID, agentID, opts...)
	if err != nil {
		return nil, err
	}
	if auditErr != nil {
		return nil, auditErr
	}
	return task, nil
}

type lockClaimWorkLog struct {
	storage.WorkLogStore
	failure *error
}

func (s lockClaimWorkLog) CreateWorkLog(ctx context.Context, data model.CreateWorkLog) (*model.WorkLog, error) {
	row, err := s.WorkLogStore.CreateWorkLog(ctx, data)
	if err != nil {
		*s.failure = err
	}
	return row, err
}

type lockClaimStatusLog struct {
	storage.StatusLogStore
	failure *error
}

func (s lockClaimStatusLog) CreateStatusTransition(ctx context.Context, data model.CreateStatusTransition) (*model.StatusTransition, error) {
	row, err := s.StatusLogStore.CreateStatusTransition(ctx, data)
	if err != nil {
		*s.failure = err
	}
	return row, err
}

// ReclaimCompletionLockClaim transfers only the retired acquisition's claimant.
func (s *TaskService) ReclaimCompletionLockClaim(ctx context.Context, taskID, holder, locker string) error {
	if s.inTransaction == nil {
		return errors.New("completion-lock handoff requires transaction")
	}
	current, err := s.getTaskForLifecycle(ctx, taskID)
	if err != nil {
		return err
	}
	if current.ClaimedBy != holder || holder == locker {
		return nil
	}
	if !isRecoverableStaleClaim(current) {
		return nil
	}
	patch := transitionLifecyclePatch(current.Status, current.Status, current.UpdatedAt, locker, nil)
	if _, err := s.updateTaskLifecycle(ctx, taskID, patch); err != nil {
		return err
	}
	return s.taskAuditor().logWorkEvent(ctx, taskID, locker, model.WorkLogEventClaim, "reclaimed dead completion-lock holder "+holder)
}

func (s *TaskService) UnlockLegacyCompletionLock(ctx context.Context, taskID, holder, agent, operator, reason string) (*model.Task, error) {
	for _, value := range []string{taskID, holder, agent, operator, reason} {
		if strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("legacy unlock requires nonempty NUL-free task, holder, coordinator, operator and reason: %w", model.ErrInvalid)
		}
	}
	if agent != taskpolicy.CoordinatorAgentID {
		return nil, fmt.Errorf("legacy unlock requires self-asserted coordinator: %w", model.ErrInvalid)
	}
	var result *model.Task
	err := s.legacyUnlockTransaction(ctx, func(store storage.Store) error {
		current, err := store.GetTask(ctx, taskID)
		if err != nil {
			return err
		}
		if current.LockedBy != holder {
			return fmt.Errorf("legacy holder mismatch: %w", model.ErrConflict)
		}
		if err := sqlite.ClearLegacyCompletionLock(ctx, store, taskID, holder, current.UpdatedAt); err != nil {
			return err
		}
		if _, err := store.CreateWorkLog(ctx, model.CreateWorkLog{TaskID: taskID, AgentName: agent, EventType: string(model.WorkLogEventRelease), Summary: fmt.Sprintf("legacy completion lock unlocked; operator=%q holder=%q reason=%q", operator, holder, reason)}); err != nil {
			return err
		}
		result, err = store.GetTask(ctx, taskID)
		return err
	})
	return result, err
}
