package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

// NULL retains the original representation of already issued acquisitions.
// Only a new grant records a negotiated version; existing grants gain no key.
func migrateV64ToV65(tx *sql.Tx) error {
	var table string
	err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='task_queue'`).Scan(&table)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrating worker grant representation: %w", err)
	}
	exists, err := tableColumnExists(tx, "task_queue", "grant_run_contract_version")
	if err != nil {
		return fmt.Errorf("checking worker grant representation: %w", err)
	}
	if exists {
		return nil
	}
	_, err = tx.Exec(`ALTER TABLE task_queue ADD COLUMN grant_run_contract_version INTEGER CHECK(grant_run_contract_version IS NULL OR grant_run_contract_version IN (1,2))`)
	if err != nil {
		return fmt.Errorf("migrating worker grant representation: %w", err)
	}
	return nil
}
