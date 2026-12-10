package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
)

// v50->v51 migration -- recording the engine and model on a gate checkpoint.
//
// A checkpoint is persisted by the executor runtime so a worker can resume a
// task after a restart. The resume path raises an escalation when the
// checkpoint is unusable (expired, corrupted, its workspace gone), and that
// escalation must name the engine and model the escalated run used: a
// redispatch with no engine cannot be leased by any worker. Those two values
// were already carried on the in-memory checkpoint; this migration makes them
// durable so they survive the restart the resume path exists to handle.

// migrateV50ToV51 adds required_engine and model to gate_checkpoints.
func migrateV50ToV51(tx *sql.Tx) error {
	// gate_checkpoints is created by the v22->v23 step, so a database that
	// predates it has nothing to widen here. The probe mirrors v36->v37.
	var name string
	err := tx.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name='gate_checkpoints'`,
	).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrating v50->v51 (probe gate_checkpoints table): %w", err)
	}

	if err := addCheckpointEngineColumns(tx); err != nil {
		return err
	}

	return nil
}

// addCheckpointEngineColumns adds the two engine columns, each idempotently.
// A column-local DEFAULT backfills existing rows with the empty string: a
// checkpoint written before this migration records no engine, which the
// redispatch path treats as unresolvable and refuses rather than guessing.
func addCheckpointEngineColumns(tx *sql.Tx) error {
	columns := []struct {
		name string
		ddl  string
	}{
		{"required_engine", `ALTER TABLE gate_checkpoints ADD COLUMN required_engine TEXT NOT NULL DEFAULT ''`},
		{"model", `ALTER TABLE gate_checkpoints ADD COLUMN model TEXT NOT NULL DEFAULT ''`},
	}
	for _, col := range columns {
		hasCol, err := tableColumnExists(tx, "gate_checkpoints", col.name)
		if err != nil {
			return fmt.Errorf("migrating v50->v51 (probe gate_checkpoints columns): %w", err)
		}
		if hasCol {
			continue
		}
		if _, err := tx.Exec(col.ddl); err != nil {
			return fmt.Errorf("migrating v50->v51 (gate_checkpoints %s): %w", col.name, err)
		}
	}
	return nil
}
