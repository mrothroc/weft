package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

const worktreeClearanceSchemaVersion = 80

// worktreeClearanceHoldDDL is the projection of the core pool's live worktree
// exclusion. It is independent of task/queue rows: a hold survives as its own
// row and is never resurrected from a deleted worktree.
const worktreeClearanceHoldDDL = `CREATE TABLE worktree_clearance_holds (
	hold_id TEXT PRIMARY KEY CHECK(hold_id<>''),
	workspace_path TEXT NOT NULL UNIQUE CHECK(workspace_path<>''),
	task_id TEXT NOT NULL,
	run_id TEXT NOT NULL CHECK(run_id<>''),
	owner TEXT NOT NULL CHECK(owner<>''),
	acquired_at TEXT NOT NULL,
	expires_at TEXT NOT NULL
) STRICT`

func init() {
	migrationSteps = append(migrationSteps, declareMigration(worktreeClearanceSchemaVersion-1, worktreeClearanceSchemaVersion, migrateWorktreeClearance, preservesTables))
}

func migrateWorktreeClearance(tx *sql.Tx) error {
	err := verifyWorktreeClearanceSchema(tx)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(worktreeClearanceHoldDDL); err != nil {
		return fmt.Errorf("create worktree clearance holds table: %w", err)
	}
	return nil
}

func verifyWorktreeClearanceSchema(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	var ddl string
	if err := q.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='table' AND name='worktree_clearance_holds'`).Scan(&ddl); err != nil {
		return fmt.Errorf("read worktree clearance holds schema: %w", err)
	}
	if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(worktreeClearanceHoldDDL) {
		return errors.New("incompatible worktree_clearance_holds table; restore a compatible local store")
	}
	return nil
}
