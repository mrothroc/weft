package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

// migrateV52ToV53 persists a clock-independent acquisition generation. Zero
// denotes an historical grant without fencing authority; no identity is guessed.
// Column order matches fresh DDL, and existing holder/terminal history is intact.
func migrateV52ToV53(tx *sql.Tx) error {
	for _, column := range []struct{ table, name, ddl string }{
		{"task_queue", "lease_generation", `ALTER TABLE task_queue ADD COLUMN lease_generation INTEGER NOT NULL DEFAULT 0 CHECK(typeof(lease_generation) = 'integer' AND lease_generation >= 0)`},
		{"gate_checkpoints", "lease_generation", `ALTER TABLE gate_checkpoints ADD COLUMN lease_generation TEXT NOT NULL DEFAULT ''`},
	} {
		var table string
		err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, column.table).Scan(&table)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("migrating v52->v53 (%s table): %w", column.table, err)
		}
		exists, err := tableColumnExists(tx, column.table, column.name)
		if err != nil {
			return fmt.Errorf("migrating v52->v53 (%s column): %w", column.table, err)
		}
		if exists {
			continue
		}
		if _, err := tx.Exec(column.ddl); err != nil {
			return fmt.Errorf("migrating v52->v53 (%s generation): %w", column.table, err)
		}
	}
	return nil
}
