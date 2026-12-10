package sqlite

import (
	"context"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

var _ storage.TaskReleaseAdditionStore = (*txStore)(nil)

func (t *txStore) RecordTaskReleaseAddition(ctx context.Context, task *model.Task, change taskaudit.ReleaseAddition, pair taskaudit.ApprovalPair) error {
	return writeTaskReleaseHistory(ctx, t.tx, task, task,
		storage.TaskLifecycleAudit{ChangedBy: pair.ApprovedBy, ChangeReason: &pair.Reason},
		taskaudit.ActionAudit{Version: 1, Event: taskaudit.ReleaseAdditionEvent,
			Approvals: pair.Entry(taskaudit.ReleaseAdditionPurpose), ReleaseAddition: &change})
}

func (t *txStore) BatchChangesTaskRelease(ctx context.Context, filter model.BatchTaskFilter, destination string) (bool, error) {
	where, args, err := batchTaskUpdateWhere(filter)
	if err != nil {
		return false, err
	}
	var changes bool
	err = t.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tasks WHERE "+where+" AND release_id IS NOT ?)",
		append(args, destination)...).Scan(&changes)
	return changes, err
}
