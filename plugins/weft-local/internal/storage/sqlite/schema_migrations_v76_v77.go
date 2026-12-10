package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

const designOperatorOverrideDDL = `CREATE TABLE design_operator_overrides (
	id TEXT NOT NULL UNIQUE,
	task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	design_id TEXT NOT NULL,
	approved_by TEXT NOT NULL CHECK(length(trim(approved_by)) > 0),
	reason TEXT NOT NULL CHECK(length(trim(reason)) > 0),
	operator_principal TEXT NOT NULL,
	authority_rule TEXT NOT NULL,
	content_sha TEXT NOT NULL,
	design_updated_at TEXT NOT NULL,
	applied_updated_at TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (design_id, applied_updated_at)
)`

func init() {
	migrationSteps = append(migrationSteps, declareMigration(76, 77, migrateDesignOperatorOverrides, preservesTables))
}

func migrateDesignOperatorOverrides(tx *sql.Tx) error {
	err := verifyDesignOperatorOverrideSchema(tx)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(designOperatorOverrideDDL); err != nil {
		return fmt.Errorf("create design operator override audit table: %w", err)
	}
	return nil
}

func verifyDesignOperatorOverrideSchema(q interface{ QueryRow(string, ...any) *sql.Row }) error {
	var ddl string
	if err := q.QueryRow(`SELECT sql FROM sqlite_schema WHERE type='table' AND name='design_operator_overrides'`).Scan(&ddl); err != nil {
		return fmt.Errorf("read design operator override audit schema: %w", err)
	}
	if normalizedDispatchDDL(ddl) != normalizedDispatchDDL(designOperatorOverrideDDL) {
		return errors.New("incompatible design_operator_overrides table; restore a compatible local store")
	}
	return nil
}
