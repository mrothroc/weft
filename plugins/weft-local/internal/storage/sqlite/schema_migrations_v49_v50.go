package sqlite

import (
	"database/sql"
	"fmt"
)

// schema_migrations_v49_v50.go holds the v49->v50 migration: task_queue gains a
// terminal_at column so a finished dispatch can report when it ended.
//
// The queue read has always advertised terminal_at, but no column backed it, and
// every terminal writer cleared the lease columns as well — so a finished row
// reported no lease history and no end time. Recording terminal_at (and keeping
// leased_at/leased_by, see the terminal UPDATE sites) makes the read able to show
// a dispatch's last lease holder and when the dispatch ended.
func migrateV49ToV50(tx *sql.Tx) error {
	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='task_queue'`).Scan(&exists); err != nil {
		return fmt.Errorf("migrating v49->v50 (probe task_queue): %w", err)
	}
	// Historical partial-store fixtures can omit the queue entirely.
	if exists == 0 {
		return nil
	}
	hasCol, err := tableColumnExists(tx, "task_queue", "terminal_at")
	if err != nil {
		return fmt.Errorf("migrating v49->v50 (probe task_queue columns): %w", err)
	}
	if hasCol {
		return nil
	}
	// Additive, no DEFAULT: rows that reached a terminal state before the
	// upgrade keep NULL terminal_at. Backfilling from tasks.completed_at would
	// attribute task completion time to a particular dispatch, which the read
	// contract explicitly refuses.
	if _, err := tx.Exec(`ALTER TABLE task_queue ADD COLUMN terminal_at DATETIME`); err != nil {
		return fmt.Errorf("migrating v49->v50 (task_queue terminal_at): %w", err)
	}
	return nil
}
