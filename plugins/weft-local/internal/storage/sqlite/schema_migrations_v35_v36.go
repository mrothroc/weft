package sqlite

// schema_migrations_v35_v36.go holds the migration helper that supports the
// v35->v36 migration -- adding the process_name column to projects so the
// per-project workflow process selection finally persists end-to-end.
// Split out of schema.go to keep that file under the per-file line cap;
// mirrors the schema_migrations_v29_v30 / v31_v32 / v32_v33 convention.
//
// Fixes the plugin model Project phantom where ProcessName was
// missing on Project/CreateProject/UpdateProject. Mirrors the host's
// internal/storage/sqlite/schema.go migrateV20ToV21 (plugin equivalence;
// both backends must stay in lockstep so custom-workflow per-project does
// not silently fall back to the global default process).

import (
	"database/sql"
	"fmt"
)

// migrateV35ToV36 adds the process_name column to the projects table.
//
// Per-project ProcessName has been part of the host model.Project since
// v20->v21 (Feb 2026) but the plugin sqlite store carried no column for
// it, causing every create/update to silently drop the field. Without the
// column, sharedtasks.localProcess.resolve falls back to the global
// default process for every project, breaking the custom-workflow
// per-project feature.
//
// Implementation note: ALTER TABLE ADD COLUMN with a column-local DEFAULT
// is supported on modern SQLite (3.26+; we use modernc.org/sqlite). The
// constant DEFAULT ” satisfies existing rows. We deliberately omit any
// CHECK constraint: process names are user-defined (bundled + custom YAML);
// resolver (internal/process.ProcessResolver) owns validation and falls
// back gracefully to FallbackProcessName for unknown values. Adding a
// CHECK would either reject valid custom processes or require schema
// migrations every time a new process ships.
//
// Idempotent: skips the ALTER when the column already exists, matching
// the v25->v26 / v26->v27 / v27->v28 pattern (fresh DBs created with the
// current schema, or stamp-downgrade test fixtures, can re-enter
// migrateSchema without erroring).
func migrateV35ToV36(tx *sql.Tx) error {
	hasCol, err := tableColumnExists(tx, "projects", "process_name")
	if err != nil {
		return fmt.Errorf("migrating v35->v36 (probe projects columns): %w", err)
	}
	if hasCol {
		return nil
	}
	if _, err := tx.Exec(`ALTER TABLE projects ADD COLUMN process_name TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("migrating v35->v36 (projects process_name): %w", err)
	}
	return nil
}
