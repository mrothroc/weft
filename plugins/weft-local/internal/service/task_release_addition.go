package service

import (
	"context"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func WithReleaseAdditionApproval(approval taskpolicy.ReleaseAdditionApproval) CreateOption {
	return func(cfg *createOptions) { cfg.releaseAddition = approval }
}

func releaseAdditionStore(tx storage.Store) (storage.TaskReleaseAdditionStore, error) {
	store, ok := tx.(storage.TaskReleaseAdditionStore)
	if !ok {
		return nil, &taskpolicy.ReleaseAdditionError{Kind: taskpolicy.ReleaseAdditionUnavailable}
	}
	return store, nil
}

func (s *TaskService) releaseAdditionTransaction(ctx context.Context, fn func(*TaskService) error) error {
	if s.inTransaction == nil && s.deps.Audit.Progress == nil {
		return &taskpolicy.ReleaseAdditionError{Kind: taskpolicy.ReleaseAdditionUnavailable}
	}
	return s.auditTransaction(ctx, func(tx storage.Store) error {
		if s.inTransaction != nil {
			return fn(s)
		}
		return fn(s.InTransaction(tx))
	})
}

func (s *TaskService) updateTaskData(ctx context.Context, id string, m taskMutation) (*model.Task, error) {
	if !hasReleaseDestination(m.data.ReleaseID) && m.releaseAddition.ApprovedBy == "" {
		return s.mutateTask(ctx, id, m)
	}
	var task *model.Task
	err := s.releaseAdditionTransaction(ctx, func(bound *TaskService) error {
		var err error
		task, err = bound.mutateTask(ctx, id, m)
		return err
	})
	if err != nil {
		return nil, err
	}
	return task, nil
}

func hasReleaseDestination(id *string) bool {
	return id != nil && strings.TrimSpace(*id) != ""
}

func (s *TaskService) checkTaskReleaseAddition(ctx context.Context, current string, dest *string, pair taskaudit.ApprovalPair) error {
	if dest == nil {
		if pair.ApprovedBy == "" {
			return nil
		}
		dest = &current
	}
	if (!hasReleaseDestination(dest) || strings.TrimSpace(*dest) == current) && pair.ApprovedBy == "" {
		return nil
	}
	return taskpolicy.CheckReleaseAddition(ctx, s.inTransaction, current, *dest, pair, true)
}

func (s *TaskService) recordReleaseAddition(ctx context.Context, task *model.Task, operation, previous string, pair taskaudit.ApprovalPair) error {
	if pair.ApprovedBy == "" {
		return nil
	}
	writer, err := releaseAdditionStore(s.inTransaction)
	if err != nil {
		return err
	}
	return writer.RecordTaskReleaseAddition(ctx, task, taskaudit.ReleaseAddition{
		Operation: operation, FromReleaseID: previous, ReleaseID: task.ReleaseID,
	}, pair)
}

// CheckBatchReleaseAddition admits same-release edits and checks the actual
// data writer's target set before either batch write stage can run.
func CheckBatchReleaseAddition(ctx context.Context, tx storage.Store, filter model.BatchTaskFilter, dest *string) error {
	if !hasReleaseDestination(dest) {
		return nil
	}
	writer, err := releaseAdditionStore(tx)
	if err != nil {
		return err
	}
	target := strings.TrimSpace(*dest)
	if changes, err := writer.BatchChangesTaskRelease(ctx, filter, target); err != nil || !changes {
		return err
	}
	return taskpolicy.CheckReleaseAddition(ctx, tx, "", target, taskaudit.ApprovalPair{}, false)
}
