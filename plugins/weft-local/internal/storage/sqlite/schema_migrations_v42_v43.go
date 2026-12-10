package sqlite

// schema_migrations_v42_v43.go adds immutable authorship to persisted designs
// so later lifecycle checks can distinguish the agent who stored a design from
// an agent claiming its implementation work.
//
// Existing rows deliberately receive the empty default. An empty author means
// "authorship was never recorded" and downstream logic treats it as
// UNDETERMINED, distinct from a design recorded as authored by somebody else.
// There is no trustworthy source from which to reconstruct historical authors,
// so this migration must not invent or backfill one.
//
// FROZEN BY DESIGN: the migration uses explicit, self-contained SQL against the
// v42 designs shape rather than a live schema helper that may evolve. It probes
// PRAGMA table_info first so re-running the step is a safe no-op. Minimal
// upgrade-source fixtures may omit designs entirely; those are also a no-op
// because the fresh-schema DDL creates the current shape when needed.

import (
	"database/sql"
	"fmt"
)

func migrateV42ToV43(tx *sql.Tx) error {
	rows, err := tx.Query(`PRAGMA table_info(designs)`)
	if err != nil {
		return fmt.Errorf("migrating v42->v43 (probe designs columns): %w", err)
	}

	hasColumns := false
	hasAuthor := false
	for rows.Next() {
		hasColumns = true
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("migrating v42->v43 (scan designs columns): %w", err)
		}
		if name == "author" {
			hasAuthor = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("migrating v42->v43 (iterate designs columns): %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("migrating v42->v43 (close designs columns): %w", err)
	}
	if !hasColumns || hasAuthor {
		return nil
	}

	if _, err := tx.Exec(`ALTER TABLE designs ADD COLUMN author TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("migrating v42->v43 (designs author): %w", err)
	}
	return nil
}
