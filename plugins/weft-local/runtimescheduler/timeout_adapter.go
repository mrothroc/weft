package runtimescheduler

import (
	"context"
	"time"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"

	"wefthq.dev/weft/internal/daemon/session"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// StorageTaskLister implements session.TaskLister by querying the storage
// layer for claimed tasks whose claimed_at predates the cutoff. This moves
// timeout detection from O(all active sessions) to O(timed-out tasks) and
// also catches orphaned claims after daemon restart.
type StorageTaskLister struct {
	store interface {
		ListTasks(ctx context.Context, filter storage.TaskFilter) ([]weftlocalmodel.Task, error)
	}
}

// NewStorageTaskLister creates a StorageTaskLister wrapping the given store.
func NewStorageTaskLister(store interface {
	ListTasks(ctx context.Context, filter storage.TaskFilter) ([]weftlocalmodel.Task, error)
}) *StorageTaskLister {
	return &StorageTaskLister{store: store}
}

// ListTimedOutTasks returns the IDs of tasks that are claimed and whose
// claimed_at timestamp is before the given cutoff.
func (s *StorageTaskLister) ListTimedOutTasks(ctx context.Context, claimedBefore time.Time) ([]string, error) {
	tasks, err := s.store.ListTasks(ctx, storage.TaskFilter{
		Status:        weftlocalmodel.TaskStatusClaimed,
		ClaimedBefore: &claimedBefore,
	})
	if err != nil {
		return nil, err
	}

	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	return ids, nil
}

// Compile-time check.
var _ session.TaskLister = (*StorageTaskLister)(nil)
