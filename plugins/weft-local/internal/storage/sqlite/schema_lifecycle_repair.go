package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// sqlNow is the SQLite expression for the current UTC timestamp in the store's
// canonical FIXED-WIDTH nanosecond format (see formatTime / core/timefmt).
// strftime %f
// yields exactly three fractional digits (milliseconds, always present);
// appending six zeros pads the fraction to nine digits so the emitted string is
// the same fixed width as every Go-side write. Fixed width is required for
// correct lexical ORDER BY on the audit column changed_at (a variable- or
// millisecond-width stamp sorts wrong against a nanosecond one). Resolution
// stays millisecond — only the WIDTH matters for byte-ordering.
const sqlNow = "strftime('%Y-%m-%dT%H:%M:%f','now') || '000000Z'"

// repairChangedBySQL is the SQL string literal crediting automatic
// pre-migration lifecycle repairs to the coordinator sentinel. Single-sourced
// from taskpolicy.CoordinatorAgentID so the privileged value cannot drift.
var repairChangedBySQL = quoteSQLString(taskpolicy.CoordinatorAgentID)

func repairClaimedTasksSQL(nowExpr string) (auditSQL, repairSQL string) {
	auditSQL = fmt.Sprintf(`INSERT INTO task_status_log (id, task_id, from_status, to_status, changed_by, changed_at, reason)
	SELECT 'repair-' || id || '-claimed-' || lower(hex(randomblob(8))), id, status, 'todo', %s, %s,
	       'pre-migration repair: malformed claimed lifecycle row'
	FROM tasks
	WHERE status = 'claimed' AND (trim(claimed_by) = '' OR claimed_at IS NULL)`, repairChangedBySQL, nowExpr)
	repairSQL = fmt.Sprintf(`UPDATE tasks
	SET status = 'todo', claimed_by = '', claimed_at = NULL, updated_at = %s
	WHERE status = 'claimed' AND (trim(claimed_by) = '' OR claimed_at IS NULL)`, nowExpr)
	return auditSQL, repairSQL
}

func repairInProgressTasksSQL(nowExpr string) (auditSQL, repairSQL string) {
	auditSQL = fmt.Sprintf(`INSERT INTO task_status_log (id, task_id, from_status, to_status, changed_by, changed_at, reason)
	SELECT 'repair-' || id || '-inprogress-' || lower(hex(randomblob(8))), id, status, 'todo', %s, %s,
	       'pre-migration repair: stale empty-agent in_progress claim'
	FROM tasks
	WHERE status = 'in_progress' AND trim(claimed_by) = ''`, repairChangedBySQL, nowExpr)
	repairSQL = fmt.Sprintf(`UPDATE tasks
	SET status = 'todo', claimed_by = '', claimed_at = NULL, updated_at = %s
	WHERE status = 'in_progress' AND trim(claimed_by) = ''`, nowExpr)
	return auditSQL, repairSQL
}

func repairCompletedTasksSQL(nowExpr string) (auditSQL, repairSQL string) {
	auditSQL = fmt.Sprintf(`INSERT INTO task_status_log (id, task_id, from_status, to_status, changed_by, changed_at, reason)
	SELECT 'repair-' || id || '-completed-' || lower(hex(randomblob(8))), id, status, status, %s, %s,
	       'pre-migration repair: malformed completed lifecycle row'
	FROM tasks
	WHERE status = 'completed' AND (completed_at IS NULL OR trim(claimed_by) != '' OR claimed_at IS NOT NULL)`, repairChangedBySQL, nowExpr)
	repairSQL = fmt.Sprintf(`UPDATE tasks
	SET completed_at = COALESCE(completed_at, updated_at, %[1]s),
	    claimed_by = '',
	    claimed_at = NULL,
	    updated_at = %[1]s
	WHERE status = 'completed' AND (completed_at IS NULL OR trim(claimed_by) != '' OR claimed_at IS NOT NULL)`, nowExpr)
	return auditSQL, repairSQL
}

// repairMalformedInProgressTasks reverts pre-existing stale empty-agent claim
// rows (status=in_progress with an empty/whitespace claimed_by) back to todo.
// These rows predate the in_progress non-empty-claimed_by lifecycle invariant
// and would otherwise be uncompletable through every legitimate path.
// The repair mirrors the Release recovery path (clear claim, revert to todo)
// so the data is consistent with what the invariant now allows.
//
// The INSERT into task_status_log and the UPDATE of tasks are wrapped in a
// single transaction: if the UPDATE fails, the audit INSERT is also rolled
// back, keeping the two tables consistent.
func (s *SQLiteStore) repairMalformedInProgressTasks() error {
	auditSQL, repairSQL := repairInProgressTasksSQL(sqlNow)
	return s.runRepairTx(auditSQL, repairSQL, "in_progress")
}

func (s *SQLiteStore) repairMalformedClaimedTasks() error {
	auditSQL, repairSQL := repairClaimedTasksSQL(sqlNow)
	return s.runRepairTx(auditSQL, repairSQL, "claimed")
}

func (s *SQLiteStore) repairMalformedCompletedTasks() error {
	auditSQL, repairSQL := repairCompletedTasksSQL(sqlNow)
	return s.runRepairTx(auditSQL, repairSQL, "completed")
}

// runRepairTx executes an audit INSERT + a task UPDATE in a single transaction.
// If the UPDATE fails the audit INSERT is also rolled back, keeping
// task_status_log and tasks mutually consistent.
func (s *SQLiteStore) runRepairTx(auditSQL, repairSQL, kind string) error {
	tx, err := beginStoreTx(context.Background(), s.db, nil)
	if err != nil {
		return fmt.Errorf("beginning %s repair transaction: %w", kind, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := runRepairSQL(tx.Tx, auditSQL, repairSQL, kind); err != nil {
		return err
	}

	return tx.Commit()
}

// runRepairSQL executes the audit + repair statements within tx.
func runRepairSQL(tx *sql.Tx, auditSQL, repairSQL, kind string) error {
	if _, err := tx.Exec(auditSQL); err != nil {
		return fmt.Errorf("auditing malformed %s task repairs: %w", kind, err)
	}
	if _, err := tx.Exec(repairSQL); err != nil {
		return fmt.Errorf("repairing malformed %s tasks: %w", kind, err)
	}
	return nil
}
