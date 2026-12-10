package sqlite

// schema_migrations_v38_v39.go holds the migration helper that supports the
// v38->v39 migration -- adding an index on work_sessions.repo_root for
// repo-scoped active provenance lookups. Split out of schema.go to keep that
// file under the per-file line cap; mirrors the schema_migrations_v37_v38
// convention.

import (
	"database/sql"
	"fmt"
)

// migrateV38ToV39 adds an index for the work-session repo_root equality filter.
//
// Idempotent: CREATE INDEX IF NOT EXISTS is safe for fresh-schema fixtures,
// stamp-downgrade tests, and partially-prepared databases that already carry
// the index but need their schema_version walked forward.
func migrateV38ToV39(tx *sql.Tx) error {
	var tableCount int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'work_sessions'`,
	).Scan(&tableCount); err != nil {
		return fmt.Errorf("migrating v38->v39 (probe work_sessions table): %w", err)
	}
	if tableCount == 0 {
		return nil
	}

	if _, err := tx.Exec(
		`CREATE INDEX IF NOT EXISTS idx_work_sessions_repo_root
		    ON work_sessions(repo_root)`,
	); err != nil {
		return fmt.Errorf("migrating v38->v39 (work_sessions repo_root index): %w", err)
	}
	return nil
}
