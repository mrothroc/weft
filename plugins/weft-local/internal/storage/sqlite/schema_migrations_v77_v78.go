package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

// tmpdirRecoveryDiscardDDL is the append-only audit of operator discards of
// held built-in tmpdir recovery rows. The queue row keeps no copy of the
// original grant after discard; this record retains it and the allocation.
const tmpdirRecoveryDiscardDDL = `CREATE TABLE tmpdir_recovery_discards (
	operation_id TEXT PRIMARY KEY NOT NULL,
	intent_digest TEXT NOT NULL CHECK(length(intent_digest)=64),
	audit_id TEXT NOT NULL UNIQUE,
	queue_id TEXT NOT NULL UNIQUE,
	task_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
	lease_fingerprint TEXT NOT NULL CHECK(length(lease_fingerprint)=64),
	original_grant_json TEXT NOT NULL CHECK(json_valid(original_grant_json)),
	runtime_locator TEXT NOT NULL CHECK(length(runtime_locator)>0),
	actor TEXT NOT NULL CHECK(length(actor)>0),
	actor_source TEXT NOT NULL CHECK(actor_source='local_os_project_owner'),
	reason TEXT NOT NULL CHECK(length(trim(reason))>0),
	recorded_at TEXT NOT NULL,
	receipt_json TEXT NOT NULL CHECK(json_valid(receipt_json))
)`

func init() {
	migrationSteps = append(migrationSteps, declareMigration(77, 78, migrateTmpdirRecoveryDiscards, preservesTables))
}

func migrateTmpdirRecoveryDiscards(tx *sql.Tx) error {
	err := verifyTmpdirRecoveryDiscardSchema(tx)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(tmpdirRecoveryDiscardDDL); err != nil {
		return fmt.Errorf("create tmpdir recovery discard audit table: %w", err)
	}
	return nil
}

func verifyTmpdirRecoveryDiscardSchema(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	var ddl string
	if err := q.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='table' AND name='tmpdir_recovery_discards'`).Scan(&ddl); err != nil {
		return fmt.Errorf("read tmpdir recovery discard audit schema: %w", err)
	}
	if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(tmpdirRecoveryDiscardDDL) {
		return errors.New("incompatible tmpdir_recovery_discards table; restore a compatible local store")
	}
	return nil
}
