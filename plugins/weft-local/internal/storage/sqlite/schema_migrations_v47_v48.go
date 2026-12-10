package sqlite

import (
	"database/sql"
	"fmt"
)

// migrateV47ToV48 adds the worker-liveness table: one row per project root,
// refreshed by whichever worker daemon is serving that project. It is the
// storage half of the dispatch-consumer liveness signal the host consults
// before reopening a task onto the task queue (which only a worker drains).
//
// The DDL is the shared workerLivenessSchemaDDL const so this frozen step and
// the fresh-schema constant cannot drift; CREATE TABLE IF NOT EXISTS makes the
// step idempotent for a database that already gained the table.
func migrateV47ToV48(tx *sql.Tx) error {
	if _, err := tx.Exec(workerLivenessSchemaDDL); err != nil {
		return fmt.Errorf("adding worker liveness table: %w", err)
	}
	return nil
}
