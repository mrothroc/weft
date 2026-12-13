package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// migrateTasksLifecycleConstraints ensures the tasks table carries all three
// lifecycle CHECK constraints:
//
//	CHECK(status != 'claimed'     OR (trim(claimed_by) != '' AND claimed_at IS NOT NULL))
//	CHECK(status != 'in_progress' OR trim(claimed_by) != '')   -- added in a later migration
//	CHECK(status != 'completed'   OR (completed_at IS NOT NULL AND trim(claimed_by) = '' AND claimed_at IS NULL))
//
// It reads the current DDL to determine whether a rebuild is necessary.
// When ALL three constraints are already present the function returns immediately
// (item 4 gating: repair queries are only executed when a rebuild is actually needed).
// When any constraint is missing, it first repairs malformed rows (transactionally,
// item 1) then rebuilds the table with all constraints in one transaction.
func (s *SQLiteStore) migrateTasksLifecycleConstraints(ctx context.Context) (retErr error) {
	needed, err := taskLifecycleRebuildNeeded(ctx, s.db)
	if err != nil || !needed {
		// DIAGNOSTIC: do not merge
		return diagStepDB("migrateTasksLifecycleConstraints.probeNeeded", s.db, err)
	}
	// PRAGMA foreign_keys is connection-local and every pooled connection
	// opens with it ON, so turning it off on the pool and then beginning on
	// the pool could land the rebuild on a different connection, where the
	// DROP below would cascade-delete every child row. Pin one connection for
	// the pragma and the whole transaction, as migrateSchema does.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("migrateTasksLifecycleConstraints.acquireConn", s.db, fmt.Errorf("acquiring lifecycle rebuild connection: %w", err))
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("migrateTasksLifecycleConstraints.disableFK", conn, fmt.Errorf("disabling FK: %w", err))
	}
	// Restore enforcement once the transaction has resolved, and surface a
	// failure: returning the connection to the pool with foreign keys off
	// would silently weaken integrity for every later caller.
	defer func() {
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA foreign_keys=ON`); err != nil && retErr == nil {
			// DIAGNOSTIC: do not merge
			retErr = diagStepConn("migrateTasksLifecycleConstraints.restoreFK", conn, fmt.Errorf("restoring FK enforcement after lifecycle rebuild: %w", err))
		}
	}()

	tx, err := BeginConnTx(ctx, conn, nil)
	if err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("migrateTasksLifecycleConstraints.beginTx", conn, fmt.Errorf("beginning lifecycle-constraint rebuild transaction: %w", err))
	}
	defer func() { _ = tx.Rollback() }()
	if err := rebuildLegacyTaskSchema(tx.Tx); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepConn("migrateTasksLifecycleConstraints.rebuild", conn, err)
	}
	// DIAGNOSTIC: do not merge
	return diagStepConn("migrateTasksLifecycleConstraints.commit", conn, tx.Commit())
}

// taskLifecycleRebuildNeeded observes the DDL without upgrading a healthy
// current store to a write transaction.
func taskLifecycleRebuildNeeded(ctx context.Context, q querier) (bool, error) {
	var ddl string
	if err := q.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&ddl); err != nil {
		return false, fmt.Errorf("reading tasks DDL: %w", err)
	}
	hasLifecycleConstraints := strings.Contains(ddl, "status != 'claimed'") &&
		strings.Contains(ddl, "status != 'in_progress'") &&
		strings.Contains(ddl, "status != 'completed'")
	hasStatusEnumCheck := strings.Contains(ddl, "status IN ('todo'")
	hasLockedByCol := strings.Contains(ddl, "locked_by")
	return !hasLifecycleConstraints || hasStatusEnumCheck || !hasLockedByCol, nil
}

func rebuildLegacyTaskSchema(tx *sql.Tx) error {
	needed, err := taskLifecycleRebuildNeeded(context.Background(), tx)
	if err != nil || !needed {
		return err
	}

	// Audit and repair malformed rows on the reserved connection before
	// copying tasks into a table with the stronger CHECK constraints.
	for _, repair := range []struct {
		name string
		sql  func(string) (string, string)
	}{
		{"claimed", repairClaimedTasksSQL},
		{"in_progress", repairInProgressTasksSQL},
		{"completed", repairCompletedTasksSQL},
	} {
		audit, update := repair.sql(sqlNow)
		if err := runRepairSQL(tx, audit, update, repair.name); err != nil {
			return err
		}
	}
	hasLockedBy, err := taskColumnPresent(tx, "locked_by")
	if err != nil {
		return fmt.Errorf("probing tasks.locked_by before lifecycle rebuild: %w", err)
	}

	hasWSJF, err := hasTaskWSJFColumns(tx)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(currentTaskRebuildDDL); err != nil {
		return fmt.Errorf("creating lifecycle rebuild table: %w", err)
	}
	// estimated_hours MUST be preserved (carries user data since v26).
	// Enforced by TestLifecycleRebuildCopySQL_PreservesEveryTaskColumn and
	// TestMigrateTasksLifecycleConstraints_TrueBranchPreservesColumns
	// (schema_lifecycle_constraints_migration_test.go): both execute this copy
	// against a row carrying a distinct value in every column and fail if any
	// column -- estimated_hours included -- is dropped or defaulted. The same
	// tests assert the rebuild DDL and the copy SQL carry the same column list,
	// so a column added to one and forgotten in the other fails without anyone
	// editing a column list.
	// locked_by is defaulted to '' on pre-v34 DBs; v34+ carries it forward.
	if _, err := tx.Exec(currentTaskRebuildCopySQL(hasLockedBy, hasWSJF)); err != nil {
		return fmt.Errorf("copying tasks into lifecycle rebuild: %w", err)
	}
	// SQLite drops table-bound triggers with the old table. Preserve their exact
	// definitions so a lifecycle rebuild cannot remove protocol fencing triggers.
	rows, err := tx.Query(`SELECT sql FROM sqlite_master WHERE type='trigger' AND tbl_name='tasks' ORDER BY name`)
	if err != nil {
		return err
	}
	var triggers []string
	for rows.Next() {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			return errors.Join(err, rows.Close())
		}
		triggers = append(triggers, ddl)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE tasks`); err != nil {
		return fmt.Errorf("dropping old tasks: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE _tasks_lifecycle_rebuild RENAME TO tasks`); err != nil {
		return fmt.Errorf("renaming lifecycle rebuild: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_epic ON tasks(epic_id)`); err != nil {
		return fmt.Errorf("recreating idx_tasks_epic: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_journey ON tasks(journey_id)`); err != nil {
		return fmt.Errorf("recreating idx_tasks_journey: %w", err)
	}

	for _, ddl := range triggers {
		if _, err := tx.Exec(ddl); err != nil {
			return fmt.Errorf("restoring task lifecycle trigger: %w", err)
		}
	}
	return nil
}

const currentTaskRebuildDDL = "CREATE TABLE _tasks_lifecycle_rebuild " + currentTaskTableDefinition

func currentTaskRebuildCopySQL(hasLockedBy, hasWSJF bool) string {
	columns := taskReadColumns
	projection := columns
	if !hasLockedBy {
		projection = strings.Replace(projection, "locked_by", "''", 1)
	}
	if !hasWSJF {
		projection = strings.Replace(projection, taskWSJFColumns, "NULL, NULL, NULL, NULL, NULL, NULL", 1)
	}
	return "INSERT INTO _tasks_lifecycle_rebuild (" + columns + ") SELECT " + projection + " FROM tasks"
}

func taskColumnPresent(q querier, name string) (bool, error) {
	var count int
	err := q.QueryRowContext(context.Background(), "SELECT count(*) FROM pragma_table_info('tasks') WHERE name = ?", name).Scan(&count)
	return count == 1, err
}
