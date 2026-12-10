package sqlite

import (
	"context"
	"database/sql"
)

// dispatchTaskHeldSQL is the shared current ledger ownership rule for competing
// execution placements. Retained released/settled history confers no ownership.
func dispatchTaskHeldSQL(prefix string) string {
	return "(" + prefix + "owns_task=1 OR (" + prefix + "authority_kind='task_execution' AND " + prefix + "holder_kind<>'none'))"
}

// An admitted intent that has never granted a worker is not an execution
// holder. Unknown legacy identity and pending retries remain competing holds.
func unacquiredDispatchIntentSQL(prefix string) string {
	return prefix + "status='pending' AND " + prefix + "run_attempt=0 AND " + admissionShapePredicate(prefix)
}

// A scheduler-linked pending run already owns its frontier occurrence. Its
// submission hold became this queue association at acceptance; discovery hints
// and an attempt count of zero cannot make that association disappear.
func unacquiredUnlinkedDispatchIntentSQL(prefix string) string {
	return unacquiredDispatchIntentSQL(prefix) + ` AND NOT EXISTS(SELECT 1 FROM dispatch_lifecycle_receipts sr WHERE sr.authority_kind='submission' AND sr.effect_kind='scheduler_transfer' AND sr.run_id=` + prefix + `run_id)`
}

// competingDispatchTaskHolds reads under the caller's serialized writer. The
// current occurrence's task ownership is exempt; callers own status and policy.
// Submission admission excludes every pending intent. Execution heads exclude
// only acquired work; their publication already fences a pending worker grant.
func competingDispatchTaskHolds(ctx context.Context, q querier, task string, a dispatchAuthority) (holds int, err error) {
	return competingDispatchTaskHoldsExceptPreparation(ctx, q, task, a, "")
}
func competingDispatchTaskHoldsExceptPreparation(ctx context.Context, q querier, task string, a dispatchAuthority, preparation string) (holds int, err error) {
	err = q.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM task_queue WHERE task_id=:task_id AND status IN ('pending','leased') AND (:include_unacquired_intents OR NOT(`+unacquiredUnlinkedDispatchIntentSQL("task_queue.")+`)))+
 (SELECT count(*) FROM adhoc_task_guards WHERE task_id=:task_id)+
 (SELECT count(*) FROM dispatch_pool_adoptions WHERE task_id=:task_id AND phase='adopted' AND :include_unacquired_intents)+
 (SELECT count(*) FROM task_completion_locks WHERE task_id=:task_id)+
(SELECT count(*) FROM tasks WHERE id=:task_id AND COALESCE(locked_by,'')<>'')+
 (SELECT count(*) FROM dispatch_lifecycle_handles WHERE task_id=:task_id AND `+dispatchTaskHeldSQL("")+` AND NOT(authority_kind=:authority_kind AND authority_id=:authority_id AND authority_scope=:authority_scope AND operation_key=:operation_key))+
 (SELECT count(*) FROM dispatch_session_reservations r WHERE r.task_id=:task_id AND r.preparation_id<>:preparation_id AND :include_session_reservations AND (r.state IN ('reserved','bound') OR (r.state='transferred' AND EXISTS(SELECT 1 FROM work_sessions w WHERE w.id=r.session_id AND w.status='active') AND NOT EXISTS(SELECT 1 FROM task_queue q WHERE q.task_id=r.task_id AND q.run_id=r.run_id AND `+unacquiredUnlinkedDispatchIntentSQL("q.")+`))))`, sql.Named("task_id", task),
		sql.Named("include_unacquired_intents", a.kind != "task_execution"),
		sql.Named("authority_kind", a.kind),
		sql.Named("authority_id", a.authority),
		sql.Named("authority_scope", a.scope),
		sql.Named("operation_key", a.operation),
		sql.Named("include_session_reservations", a.kind != "submission"),
		sql.Named("preparation_id", preparation),
	).Scan(&holds)

	return holds, err
}
