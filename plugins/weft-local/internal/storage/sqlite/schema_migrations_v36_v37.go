package sqlite

// schema_migrations_v36_v37.go holds the migration helper that supports the
// v36->v37 migration -- adding the workspace_uri column to gate_checkpoints
// so a dehydrated workspace's durable-storage URI persists across restarts
// and can drive checkpoint resume via rehydration. Split out of schema.go to
// keep that file under the per-file line cap; mirrors the
// schema_migrations_v35_v36 convention.

import (
	"database/sql"
	"errors"
	"fmt"
)

// migrateV36ToV37 adds the workspace_uri column to the gate_checkpoints table.
//
// The core checkpoint record (core/executor.GateCheckpoint) has long carried
// a WorkspaceURI field, but the plugin sqlite checkpoint store never persisted
// it. Without the column the URI is lost on every Save/Load round-trip, so a
// worker whose local filesystem does not survive a restart could never
// rehydrate its workspace from durable storage — it would always fall back to
// the WORKSPACE_MISSING escalation. Persisting the URI is what makes the
// checkpoint-resume rehydration path (core/worker/loop_resume.go) functional
// across process replacement.
//
// Implementation note: ALTER TABLE ADD COLUMN with a column-local DEFAULT is
// supported on modern SQLite (3.26+; we use modernc.org/sqlite). The constant
// DEFAULT ” satisfies existing rows (an empty URI simply means "no durable
// workspace", which preserves the existing local-path-only behavior).
//
// Idempotent: skips the ALTER when the column already exists, matching the
// v35->v36 pattern (fresh DBs created with the current schema, or
// stamp-downgrade test fixtures, can re-enter migrateSchema without erroring).
func migrateV36ToV37(tx *sql.Tx) error {
	// Some upgrade-source test fixtures stamp a minimal DB that does not seed
	// every table. When gate_checkpoints is absent there is nothing to widen
	// — the fresh-schema DDL creates it with workspace_uri already present at
	// first opening, so this migration is a no-op for those DBs.
	var name string
	err := tx.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name='gate_checkpoints'`,
	).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrating v36->v37 (probe gate_checkpoints table): %w", err)
	}

	hasCol, err := tableColumnExists(tx, "gate_checkpoints", "workspace_uri")
	if err != nil {
		return fmt.Errorf("migrating v36->v37 (probe gate_checkpoints columns): %w", err)
	}
	if hasCol {
		return nil
	}
	if _, err := tx.Exec(`ALTER TABLE gate_checkpoints ADD COLUMN workspace_uri TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("migrating v36->v37 (gate_checkpoints workspace_uri): %w", err)
	}
	return nil
}
