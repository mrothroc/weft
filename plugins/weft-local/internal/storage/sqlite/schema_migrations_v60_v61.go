package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

// migrateV60ToV61 persists checkpoint command identity and gate invocations.
// Existing rows read an empty command id and no invocations: the migration
// invents no identity for a checkpoint written before it existed.
func migrateV60ToV61(tx *sql.Tx) error {
	var name string
	err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='gate_checkpoints'`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrating v60->v61 (checkpoint table): %w", err)
	}
	for _, column := range []struct{ name, ddl string }{
		{"command_id", `ALTER TABLE gate_checkpoints ADD COLUMN command_id TEXT NOT NULL DEFAULT ''`},
		{"gate_invocations", `ALTER TABLE gate_checkpoints ADD COLUMN gate_invocations TEXT NOT NULL DEFAULT '[]'`},
	} {
		exists, err := tableColumnExists(tx, "gate_checkpoints", column.name)
		if err != nil {
			return fmt.Errorf("migrating v60->v61 (%s column): %w", column.name, err)
		}
		if exists {
			continue
		}
		if _, err := tx.Exec(column.ddl); err != nil {
			return fmt.Errorf("migrating v60->v61 (%s): %w", column.name, err)
		}
	}
	return nil
}
