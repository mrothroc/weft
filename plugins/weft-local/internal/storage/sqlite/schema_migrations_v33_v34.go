package sqlite

// schema_migrations_v33_v34.go holds the helper that supports the
// v33->v34 post-transaction repair -- adding the locked_by column to tasks
// and dropping the status enum CHECK. Split out of schema.go to keep that
// file under the per-file line cap; mirrors the schema_migrations_v29_v30.go
// convention.
//
// The actual rebuild lives in schema_lifecycle_constraints_migration.go's
// migrateTasksLifecycleConstraints (idempotent probe-then-rebuild pattern).
// This file owns two pieces that rebuild consumes: the locked_by
// column-presence probe, which decides whether the INSERT...SELECT must
// default locked_by (pre-v34 DBs) or carry it forward (v34+ DBs), and
// tasksLifecycleRebuildDDL, the rebuilt tasks table's CREATE TABLE.

import "database/sql"

// tasksLifecycleRebuildDDL is the CREATE TABLE for the tasks-table rebuild in
// migrateTasksLifecycleConstraints. It is a package-level const rather than an
// inline literal so the lifecycle-constraint tests can create the rebuild
// table in isolation and assert its column list against both the live tasks
// schema and the INSERT...SELECT's column list. Any user-data column missing
// here is destroyed by construction when the rebuild runs; the tests derive
// the expected set from this DDL rather than a hand-written list.
const tasksLifecycleRebuildDDL = `CREATE TABLE _tasks_lifecycle_rebuild (
		id              TEXT PRIMARY KEY,
		project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		epic_id         TEXT REFERENCES epics(id) ON DELETE SET NULL,
		journey_id      TEXT REFERENCES user_journeys(id) ON DELETE SET NULL,
		release_id      TEXT REFERENCES releases(id) ON DELETE SET NULL,
		title           TEXT NOT NULL,
		description     TEXT NOT NULL DEFAULT '',
		acceptance_criteria TEXT NOT NULL DEFAULT '',
		status          TEXT NOT NULL DEFAULT 'todo',
		priority        TEXT NOT NULL DEFAULT 'medium'
		                CHECK(priority IN ('critical','high','medium','low')),
		assigned_to     TEXT NOT NULL DEFAULT '',
		claimed_by      TEXT NOT NULL DEFAULT '',
		claimed_at      TEXT,
		locked_by       TEXT NOT NULL DEFAULT '',
		estimated_hours REAL NOT NULL DEFAULT 0
		                CHECK(estimated_hours >= 0),
		created_at      TEXT NOT NULL,
		updated_at      TEXT NOT NULL,
		completed_at    TEXT,
		CHECK(status != 'claimed' OR (trim(claimed_by) != '' AND claimed_at IS NOT NULL)),
		CHECK(status != 'in_progress' OR trim(claimed_by) != ''),
		CHECK(status != 'completed' OR (completed_at IS NOT NULL AND trim(claimed_by) = '' AND claimed_at IS NULL))
	)`

// lifecycleRebuildCopySQL returns the INSERT...SELECT used by
// migrateTasksLifecycleConstraints to copy rows into the rebuilt tasks
// table. When hasLockedBy is true the source row already carries the
// column (v34+ DBs); when false the source predates v34 and the SELECT
// substitutes ” for the new column.
func lifecycleRebuildCopySQL(hasLockedBy bool) string {
	if hasLockedBy {
		return `INSERT INTO _tasks_lifecycle_rebuild (id, project_id, epic_id, journey_id,
		release_id, title, description, acceptance_criteria, status, priority,
		assigned_to, claimed_by, claimed_at, locked_by, estimated_hours, created_at, updated_at, completed_at)
		SELECT id, project_id, epic_id, journey_id, release_id, title, description,
		acceptance_criteria, status, priority, assigned_to, claimed_by, claimed_at,
		locked_by, estimated_hours, created_at, updated_at, completed_at FROM tasks`
	}
	return `INSERT INTO _tasks_lifecycle_rebuild (id, project_id, epic_id, journey_id,
		release_id, title, description, acceptance_criteria, status, priority,
		assigned_to, claimed_by, claimed_at, locked_by, estimated_hours, created_at, updated_at, completed_at)
		SELECT id, project_id, epic_id, journey_id, release_id, title, description,
		acceptance_criteria, status, priority, assigned_to, claimed_by, claimed_at,
		'', estimated_hours, created_at, updated_at, completed_at FROM tasks`
}

// tasksHasLockedBy reports whether the live tasks table has the locked_by
// column. Used by migrateTasksLifecycleConstraints to decide whether the
// rebuild's INSERT...SELECT must default the new column or carry it forward
// from the existing row. Operates on s.db (not inside a tx) because the
// lifecycle-constraint rebuild flips PRAGMA foreign_keys outside any tx,
// and modernc.org/sqlite serializes the connection while a tx is open --
// a sibling Query against s.db inside the rebuild tx would deadlock.
func (s *SQLiteStore) tasksHasLockedBy() (bool, error) {
	rows, err := s.db.Query(`PRAGMA table_info(tasks)`)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return false, err
		}
		if name == "locked_by" {
			return true, nil
		}
	}
	return false, rows.Err()
}
