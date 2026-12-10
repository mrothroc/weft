package sqlite

import "context"

func dispatchSessionProtected(ctx context.Context, q querier, id string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_session_reservations WHERE session_id=? AND state IN ('reserved','bound')`, id).Scan(&n)
	return n != 0, err
}

// This predicate is also enforced by the task delete trigger for FK cascades.
func assertDispatchTaskDeletable(ctx context.Context, q querier, id string) error {
	// Acquire the writer even when no ownership row exists.
	if _, err := q.ExecContext(ctx, `UPDATE tasks SET id=id WHERE 0`); err != nil {
		return err
	}
	var held int
	err := q.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM dispatch_lifecycle_handles WHERE task_id=? AND owns_task=1)+
 (SELECT count(*) FROM dispatch_session_reservations r WHERE r.task_id=? AND (
 r.state IN ('reserved','bound') OR (r.state='transferred' AND (
 EXISTS(SELECT 1 FROM work_sessions w WHERE w.id=r.session_id AND w.status='active') OR
 EXISTS(SELECT 1 FROM task_queue q WHERE q.task_id=r.task_id AND q.run_id=r.run_id AND q.status IN ('pending','leased'))))))`, id, id).Scan(&held)
	if err != nil {
		return err
	}
	if held != 0 {
		return reservationConflict("dispatch_lifecycle_busy")
	}
	return nil
}
