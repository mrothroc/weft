package sqlite

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// UpdateTaskLifecycleWithAudit uses the same SQLite transaction for the OCC
// update and its history row. Exports are buffered by txStore until commit.
// Never replace this with UpdateTaskLifecycle followed by a checked audit call:
// that leaves the task completed without its summary when the second write fails.
func (s *SQLiteStore) UpdateTaskLifecycleWithAudit(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate) (*model.Task, error) {
	return updateLifecycleWithAudit(ctx, id, p, func(fn func(*txStore) error) error {
		return s.WithTx(ctx, func(tx storage.Store) error { return fn(tx.(*txStore)) })
	})
}
func (t *txStore) UpdateTaskLifecycleWithAudit(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate) (*model.Task, error) {
	return updateLifecycleWithAudit(ctx, id, p, func(fn func(*txStore) error) error { return fn(t) })
}

type lifecycleAuditReceipt struct {
	storage.TaskLifecycleUpdate
	audit storage.TaskLifecycleAudit
}

func (p lifecycleAuditReceipt) LifecycleAudit() storage.TaskLifecycleAudit { return p.audit }

func updateLifecycleWithAudit(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate, withTx func(func(*txStore) error) error) (*model.Task, error) {
	audit := p.LifecycleAudit()
	if audit.StatusHistoryRecorded != nil {
		*audit.StatusHistoryRecorded = false
	}
	if !audit.WriteStatusHistory || strings.TrimSpace(audit.ChangedBy) == "" || audit.ChangeReason == nil || p.Status() == nil {
		return nil, fmt.Errorf("audited lifecycle requires status, actor and reason: %w", model.ErrInvalid)
	}
	var result *model.Task
	var recorded bool
	writeAudit := audit
	writeAudit.StatusHistoryRecorded = &recorded
	err := withTx(func(tx *txStore) error {
		current, err := tx.GetTask(ctx, id)
		if err != nil {
			return err
		}
		result, err = tx.UpdateTaskLifecycle(ctx, id, lifecycleAuditReceipt{TaskLifecycleUpdate: p, audit: writeAudit})
		if err != nil || recorded {
			return err
		}
		_, err = tx.CreateStatusTransition(ctx, model.CreateStatusTransition{
			TaskID: id, FromStatus: string(current.Status), ToStatus: string(result.Status),
			ChangedBy: audit.ChangedBy, Reason: *audit.ChangeReason,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if audit.StatusHistoryRecorded != nil {
		*audit.StatusHistoryRecorded = true
	}
	return result, nil
}
