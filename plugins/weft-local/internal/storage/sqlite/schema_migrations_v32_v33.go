package sqlite

import (
	"database/sql"
	"fmt"
)

// migrateV32ToV33 adds a descending index on work_sessions.created_at
// identified in a prior review. The list path issues `ORDER BY created_at DESC,
// id DESC` which without an index forces a full scan + sort on every
// listing — the release-shipped gate and operator-facing list views all
// hit this path.
//
// Strictly additive: a single CREATE INDEX IF NOT EXISTS so re-application
// is a no-op. Mirrors the index entry in workSessionsSchemaDDL (schema.go)
// so the fresh-DB path and the migration path remain in lockstep.
//
// Test coverage:
// schema_test.go::TestMigration_V32ToV33AddsCreatedAtIndex drops the
// index, rewinds _weft_meta.value to '32', and asserts the auto-migration
// restores the index in the same shape.
//
// Lives in a dedicated file (not in schema.go) to keep schema.go under
// the per-file line cap enforced by lint-file-length — mirrors the
// schema_migrations_v31_v32.go precedent.
func migrateV32ToV33(tx *sql.Tx) error {
	if _, err := tx.Exec(
		`CREATE INDEX IF NOT EXISTS idx_work_sessions_created_at
		    ON work_sessions(created_at DESC)`,
	); err != nil {
		return fmt.Errorf("migrating v32->v33 (work_sessions created_at index): %w", err)
	}
	return nil
}
