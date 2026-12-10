package sqlite

// schema_migrations_v29_v30.go holds the v29->v30 migration step. Split out
// of schema.go to keep that file under the per-file line limit; the
// migrationSteps registration in schema.go references this function.

import (
	"database/sql"
	"fmt"
)

// migrateV29ToV30 mirrors the top-level v29->v30 migration: adds
// releases.source_sha so the release_shipped gate's Q4
// stale-snapshot check has a comparand. See
// internal/storage/sqlite/schema.go::migrateV29ToV30 for the
// canonical rationale. Strictly
// additive ALTER TABLE ADD COLUMN with a non-null ” default —
// idempotent and safe to re-run.
func migrateV29ToV30(tx *sql.Tx) error {
	hasSourceSHA, err := tableColumnExists(tx, "releases", "source_sha")
	if err != nil {
		return fmt.Errorf("migrating v29->v30 (probe releases source_sha): %w", err)
	}
	if !hasSourceSHA {
		if _, err := tx.Exec(`ALTER TABLE releases ADD COLUMN source_sha TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("migrating v29->v30 (releases source_sha): %w", err)
		}
	}
	return nil
}
