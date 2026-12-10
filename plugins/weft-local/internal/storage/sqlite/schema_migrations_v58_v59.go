package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// migrateV58ToV59 preserves historical rows with unresolved NULL identity.
func migrateV58ToV59(tx *sql.Tx) error {
	var table string
	err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='task_queue'`).Scan(&table)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, statement := range []string{
		`ALTER TABLE task_queue ADD COLUMN admission_key TEXT`,
		`ALTER TABLE task_queue ADD COLUMN admission_digest TEXT`,
		`ALTER TABLE task_queue ADD COLUMN run_id TEXT`,
		`ALTER TABLE task_queue ADD COLUMN dispatched_at TEXT`,
		`ALTER TABLE task_queue ADD COLUMN placement TEXT`,
		`ALTER TABLE task_queue ADD COLUMN predecessor_run_id TEXT`,
		`ALTER TABLE task_queue ADD COLUMN run_attempt INTEGER CHECK(run_attempt IS NULL OR (typeof(run_attempt)='integer' AND run_attempt>=0))`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_task_queue_admission_key ON task_queue(admission_key) WHERE admission_key IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_task_queue_run_id ON task_queue(run_id) WHERE run_id IS NOT NULL`,
	} {
		if strings.HasPrefix(statement, "ALTER TABLE") {
			name := strings.Fields(statement)[5]
			exists, err := tableColumnExists(tx, "task_queue", name)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
		}
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("migrating pool run identity: %w", err)
		}
	}
	return nil
}
