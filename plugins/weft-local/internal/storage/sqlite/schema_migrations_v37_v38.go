package sqlite

// schema_migrations_v37_v38.go holds the migration helper that supports the
// v37->v38 migration -- adding the interchange_imports ledger table so exact
// replay of an already-applied interchange envelope is a no-op. Split out of
// schema.go to keep that file under the per-file line cap; mirrors the
// schema_migrations_v36_v37 convention.

import (
	"database/sql"
	"fmt"
)

// migrateV37ToV38 adds the interchange_imports table.
//
// Idempotent: CREATE TABLE IF NOT EXISTS is safe for fresh-schema fixtures,
// stamp-downgrade tests, and partially-prepared databases that already carry
// the table but need their schema_version walked forward.
func migrateV37ToV38(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS interchange_imports (
		envelope_sha256 TEXT PRIMARY KEY,
		format_version  TEXT NOT NULL,
		imported_count  INTEGER NOT NULL CHECK(imported_count >= 0),
		counts_json     TEXT NOT NULL,
		source_map_json TEXT NOT NULL,
		created_at      TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrating v37->v38 (interchange_imports): %w", err)
	}
	return nil
}
