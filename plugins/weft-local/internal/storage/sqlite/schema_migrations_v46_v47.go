package sqlite

import (
	"database/sql"
	"fmt"
)

// Frozen index-only migration. Releases already have a UNIQUE(project_id,name)
// index and decisions have idx_decisions_project_id. Add a leading project key
// only where missing; do not duplicate those existing access paths.
func migrateV46ToV47(tx *sql.Tx) error {
	for _, table := range []string{"tasks", "epics"} {
		var exists int
		if err := tx.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists); err != nil {
			return err
		}
		// Historical partial-store fixtures can omit these tables.
		if exists == 0 {
			continue
		}
		if _, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_" + table + "_project_id ON " + table + "(project_id)"); err != nil {
			return fmt.Errorf("adding %s project index: %w", table, err)
		}
	}
	return nil
}
