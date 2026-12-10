package sqlite

import (
	"context"
	"errors"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// NewLeaseCheckpointStore authenticates bound writes with this registered
// provider scope. The ordinary constructor remains trusted data serialization.
func NewLeaseCheckpointStore(l *SQLiteTaskLeaser) *SQLiteCheckpointStore {
	return &SQLiteCheckpointStore{db: l.db, leaser: l}
}

func (s *SQLiteCheckpointStore) checkpointMutation(ctx context.Context, taskID string, remove bool, fn func(context.Context) error) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok {
		return fn(ctx)
	}
	if s.leaser == nil || binding.TaskID != taskID {
		return errors.New("bound checkpoint requires authenticated provider scope")
	}
	if ctx.Value(leaseTransactionKey{}) != nil {
		return fn(ctx)
	}
	terminal := false
	if remove {
		var status string
		if err := s.db.QueryRowContext(ctx, `SELECT status FROM task_queue WHERE id=?`, binding.Lease.Token).Scan(&status); err != nil {
			return err
		}
		terminal = status == queueStatusCompleted || status == queueStatusFailed
	}
	return s.leaser.WithLeaseMutation(ctx, &SQLiteStore{db: s.db, projectRoot: s.leaser.projectRoot}, terminal, func(scoped context.Context, _ storage.Store) error { return fn(scoped) })
}
func (s *SQLiteCheckpointStore) checkpointSQL(ctx context.Context) queueSQL {
	if s.leaser != nil {
		return s.leaser.mutationSQL(ctx)
	}
	return s.db
}
