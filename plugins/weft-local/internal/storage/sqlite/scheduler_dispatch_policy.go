package sqlite

import (
	"context"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type schedulerPolicyCursor struct {
	Status    model.TaskStatus `json:"status"`
	UpdatedAt time.Time        `json:"updated_at"`
}

func (s *SQLiteStore) WithSchedulerPolicy(ctx context.Context, selection daemonproto.SchedulerDispatchSelection, now func() time.Time, read func(storage.Store, *model.Task) error) error {
	if !daemonproto.ValidSchedulerDispatchSelection(selection) || now == nil || read == nil {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		if err := dispatchReservationWriter(ctx, t.tx, selection.Origin.ProviderNamespace); err != nil {
			return err
		}
		if err := t.validateSchedulerSelection(ctx, selection, "", now().UTC()); err != nil {
			return err
		}
		task, err := t.schedulerPolicyTask(ctx, selection.Origin.WorkKey)
		if err != nil {
			return err
		}
		return read(t, task)
	})
}

func (t *txStore) schedulerPolicyTask(ctx context.Context, taskID string) (*model.Task, error) {
	var raw []byte
	if err := t.tx.QueryRowContext(ctx, "SELECT occurrence_policy FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=?", taskID).Scan(&raw); err != nil {
		return nil, err
	}
	var cursor schedulerPolicyCursor
	if err := jsonstrict.Decode(raw, &cursor); err != nil || cursor.Status == "" || cursor.UpdatedAt.IsZero() {
		return nil, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	task, err := t.GetTask(ctx, taskID)
	if err != nil {
		return nil, &storage.SchedulerTaskReadError{Err: err}
	}
	// Claim is an authority change rather than a workflow-policy decision. Retain
	// every fresh task field while interpreting status from the captured cursor.
	task.Status = cursor.Status
	task.ClaimedBy = ""
	task.ClaimedAt = nil
	return task, nil
}
