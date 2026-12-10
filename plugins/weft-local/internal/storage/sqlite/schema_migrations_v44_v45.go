package sqlite

// schema_migrations_v44_v45.go adds the materialized forward pointer used by
// plain decision reads. Existing decisions remain unchanged and receive the
// empty "not superseded" sentinel; historical supersedes edges require a
// separate audited reconciliation rather than an ambiguous automatic backfill.

import (
	"database/sql"
	"fmt"
)

func migrateV44ToV45(tx *sql.Tx) error {
	var tableCount int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'decisions'`,
	).Scan(&tableCount); err != nil {
		return fmt.Errorf("migrating v44->v45 (probe decisions table): %w", err)
	}
	if tableCount == 0 {
		return nil
	}
	hasSupersededBy, err := tableColumnExists(tx, "decisions", "superseded_by")
	if err != nil {
		return fmt.Errorf("migrating v44->v45 (probe decisions columns): %w", err)
	}
	if hasSupersededBy {
		return nil
	}

	if _, err := tx.Exec(`ALTER TABLE decisions ADD COLUMN superseded_by TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("migrating v44->v45 (decisions superseded_by): %w", err)
	}
	return nil
}
