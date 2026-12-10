package sqlite

import (
	"database/sql"
	"fmt"
)

// pendingEscalationsSchemaDDL is shared by fresh stores and the additive
// migration. No task FK may cascade-delete an undelivered question.
const pendingEscalationsSchemaDDL = `
CREATE TABLE IF NOT EXISTS pending_escalations (
 pause_id TEXT PRIMARY KEY,
 task_id TEXT NOT NULL,
 project_root TEXT NOT NULL,
 payload_version INTEGER NOT NULL,
 event_json TEXT NOT NULL,
 created_at TEXT NOT NULL,
 consumed_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_pending_escalations_delivery
 ON pending_escalations(pause_id) WHERE consumed_at IS NULL;
`

func migrateV48ToV49(tx *sql.Tx) error {
	if _, err := tx.Exec(pendingEscalationsSchemaDDL); err != nil {
		return fmt.Errorf("adding pending escalations: %w", err)
	}
	return nil
}
