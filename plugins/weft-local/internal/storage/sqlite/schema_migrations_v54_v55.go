package sqlite

import "database/sql"

func migrateV54ToV55(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS task_completion_locks (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 locker_id TEXT NOT NULL,
 queue_id TEXT NOT NULL,
 lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
 lease_root TEXT NOT NULL
);
`)
	return err
}
