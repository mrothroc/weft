package sqlite

import (
	"database/sql"
	"fmt"
)

// migrateV23ToV24 rebuilds the tasks table to widen the status CHECK to include
// 'escalated'. SQLite doesn't support ALTER CONSTRAINT.
//
// Rebuild pattern: build a new table under a temp name, copy rows across, drop
// the old table, then RENAME THE NEW TABLE INTO PLACE — matching the canonical
// migrateTasksLifecycleConstraints. This deliberately does NOT rename the live
// tasks table away first: with legacy_alter_table=OFF (the modernc.org/sqlite
// default) `ALTER TABLE tasks RENAME TO tasks_old` rewrites every child table's
// FK clause (task_dependencies, task_progress, task_status_log, work_logs,
// designs) to reference tasks_old, leaving those references dangling once the
// old table is dropped. Renaming the new table into place keeps child FK
// references pointing at `tasks` and produces a clean PRAGMA foreign_key_check.
//
// FK enforcement is disabled for the whole migration by migrateSchema (which
// holds a dedicated connection with PRAGMA foreign_keys=OFF for the duration of
// the migration transaction); a table rebuild that drops the FK-referenced
// `tasks` would otherwise cascade-delete child rows.
func migrateV23ToV24(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE _tasks_v24_rebuild (
		id              TEXT PRIMARY KEY,
		project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		epic_id         TEXT REFERENCES epics(id) ON DELETE SET NULL,
		journey_id      TEXT REFERENCES user_journeys(id) ON DELETE SET NULL,
		release_id      TEXT REFERENCES releases(id) ON DELETE SET NULL,
		title           TEXT NOT NULL,
		description     TEXT NOT NULL DEFAULT '',
		acceptance_criteria TEXT NOT NULL DEFAULT '',
		status          TEXT NOT NULL DEFAULT 'todo'
		                CHECK(status IN ('todo','in_progress','blocked','completed','cancelled',
		                                 'claimed','needs_design','design_ready','ready_for_implementation',
		                                 'escalated')),
		priority        TEXT NOT NULL DEFAULT 'medium'
		                CHECK(priority IN ('critical','high','medium','low')),
		assigned_to     TEXT NOT NULL DEFAULT '',
		claimed_by      TEXT NOT NULL DEFAULT '',
		claimed_at      TEXT,
		created_at      TEXT NOT NULL,
		updated_at      TEXT NOT NULL,
		completed_at    TEXT
	)`); err != nil {
		return fmt.Errorf("migrating v23->v24 (create tasks rebuild): %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO _tasks_v24_rebuild (
		id, project_id, epic_id, journey_id, release_id, title, description,
		acceptance_criteria, status, priority, assigned_to, claimed_by,
		claimed_at, created_at, updated_at, completed_at
	)
	SELECT
		id, project_id, epic_id, journey_id, release_id, title, description,
		acceptance_criteria, status, priority, assigned_to, claimed_by,
		claimed_at, created_at, updated_at, completed_at
	FROM tasks`); err != nil {
		return fmt.Errorf("migrating v23->v24 (copy tasks): %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE tasks`); err != nil {
		return fmt.Errorf("migrating v23->v24 (drop old tasks): %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE _tasks_v24_rebuild RENAME TO tasks`); err != nil {
		return fmt.Errorf("migrating v23->v24 (rename rebuild into place): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_epic ON tasks(epic_id)`); err != nil {
		return fmt.Errorf("migrating v23->v24 (idx_tasks_epic): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_journey ON tasks(journey_id)`); err != nil {
		return fmt.Errorf("migrating v23->v24 (idx_tasks_journey): %w", err)
	}
	return nil
}

// migrateV25ToV26 adds the estimated_hours column to tasks (hours; 0 = unset).
// Idempotent: skips the ALTER when the column already exists (e.g. fresh DBs
// created with the current schema, or stamp-downgrade test fixtures).
func migrateV25ToV26(tx *sql.Tx) error {
	hasCol, err := taskColumnExists(tx, "estimated_hours")
	if err != nil {
		return fmt.Errorf("migrating v25->v26 (probe tasks columns): %w", err)
	}
	if hasCol {
		return nil
	}
	if _, err := tx.Exec(`ALTER TABLE tasks ADD COLUMN estimated_hours REAL NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("migrating v25->v26 (tasks estimated_hours): %w", err)
	}
	return nil
}

// taskColumnExists reports whether the named column is present on the tasks
// table. Used to make column-add migrations idempotent.
func taskColumnExists(tx *sql.Tx, column string) (bool, error) {
	return tableColumnExists(tx, "tasks", column)
}

// tableColumnExists reports whether the named column is present on the given
// table. Used to make column-add migrations idempotent across any table.
func tableColumnExists(tx *sql.Tx, table, column string) (bool, error) {
	// PRAGMA does not support bind parameters in all SQLite builds; the
	// caller passes a hardcoded identifier — never user input.
	rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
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
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// migrateV26ToV27 adds project_root to task_queue so the local SQLite
// leaser can scope leases to the worker's pinned project_root. Mirrors
// internal/storage/sqlite/schema.go::migrateV26ToV27 — the plugin keeps
// its own copy of the schema by design (plugin equivalence).
func migrateV26ToV27(tx *sql.Tx) error {
	hasCol, err := tableColumnExists(tx, "task_queue", "project_root")
	if err != nil {
		return fmt.Errorf("migrating v26->v27 (probe task_queue columns): %w", err)
	}
	if hasCol {
		return nil
	}
	if _, err := tx.Exec(`ALTER TABLE task_queue ADD COLUMN project_root TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("migrating v26->v27 (task_queue project_root): %w", err)
	}
	return nil
}

// migrateV27ToV28 adds the priority column to the projects table so the
// long-standing `Priority` field on model.CreateProject finally persists
// end-to-end. An earlier fix surfaced the silent-data-loss bug: the field
// had been accepted at the create boundary but dropped before storage. Uses
// task-priority vocabulary
// ("critical","high","medium","low") with default "medium". Mirrors the
// top-level migration in internal/storage/sqlite/schema.go (plugin
// equivalence; both backends must stay in lockstep).
//
// Implementation note: ALTER TABLE ADD COLUMN with a column-local CHECK
// constraint that references only the column itself is supported in modern
// SQLite (3.26+; we use modernc.org/sqlite). The constant DEFAULT 'medium'
// satisfies the CHECK for every pre-existing row. This avoids a full table
// rebuild and the associated FK-cascade gymnastics around the dependent
// releases/epics/tasks chain.
//
// Idempotent: skips the ALTER when the column already exists (matches the
// v25->v26 / v26->v27 idempotency pattern for fresh DBs).
func migrateV27ToV28(tx *sql.Tx) error {
	hasCol, err := tableColumnExists(tx, "projects", "priority")
	if err != nil {
		return fmt.Errorf("migrating v27->v28 (probe projects columns): %w", err)
	}
	if hasCol {
		return nil
	}
	if _, err := tx.Exec(`ALTER TABLE projects ADD COLUMN priority TEXT NOT NULL DEFAULT 'medium'
		CHECK(priority IN ('critical','high','medium','low'))`); err != nil {
		return fmt.Errorf("migrating v27->v28 (projects priority): %w", err)
	}
	return nil
}

// migrateV28ToV29 mirrors the top-level v28->v29 migration: adds the
// release_id and source_sha columns plus the release-scoped lookup
// index on review_results. See internal/storage/sqlite/schema.go for
// the canonical rationale. The plugin-local schema must stay in lockstep
// so the embeddedstorage handler observes the same column set.
func migrateV28ToV29(tx *sql.Tx) error {
	hasRelease, err := tableColumnExists(tx, "review_results", "release_id")
	if err != nil {
		return fmt.Errorf("migrating v28->v29 (probe review_results columns): %w", err)
	}
	if !hasRelease {
		if _, err := tx.Exec(`ALTER TABLE review_results ADD COLUMN release_id TEXT`); err != nil {
			return fmt.Errorf("migrating v28->v29 (review_results release_id): %w", err)
		}
	}
	hasSourceSHA, err := tableColumnExists(tx, "review_results", "source_sha")
	if err != nil {
		return fmt.Errorf("migrating v28->v29 (probe review_results source_sha): %w", err)
	}
	if !hasSourceSHA {
		if _, err := tx.Exec(`ALTER TABLE review_results ADD COLUMN source_sha TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("migrating v28->v29 (review_results source_sha): %w", err)
		}
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_review_results_release
		ON review_results(release_id, review_type, created_at)`); err != nil {
		return fmt.Errorf("migrating v28->v29 (review_results release index): %w", err)
	}
	return nil
}

// migrateV29ToV30 lives in schema_migrations_v29_v30.go to keep this
// file under the per-file line limit.
