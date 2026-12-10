package sqlite

import (
	"database/sql"
	"fmt"
)

// schema_migrations_early.go houses the legacy v13->v23 in-tx migration
// helpers. They were extracted from schema.go to keep that file under the
// per-file line cap enforced by lint-file-length. Mirrors the precedent set
// by schema_migrations_v29_v30.go and the slot-renumbered v31->v36 files
// that landed alongside an earlier plugin-storage cutover.

func migrateV13ToV14(tx *sql.Tx) error {
	if _, err := tx.Exec(`ALTER TABLE tasks ADD COLUMN epic_id TEXT REFERENCES epics(id) ON DELETE SET NULL`); err != nil {
		return fmt.Errorf("migrating v13->v14 (tasks epic_id): %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE tasks ADD COLUMN journey_id TEXT REFERENCES user_journeys(id) ON DELETE SET NULL`); err != nil {
		return fmt.Errorf("migrating v13->v14 (tasks journey_id): %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE tasks ADD COLUMN acceptance_criteria TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("migrating v13->v14 (tasks acceptance_criteria): %w", err)
	}
	return nil
}

func migrateV14ToV15(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_epic ON tasks(epic_id)`); err != nil {
		return fmt.Errorf("migrating v14->v15 (idx_tasks_epic): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_tasks_journey ON tasks(journey_id)`); err != nil {
		return fmt.Errorf("migrating v14->v15 (idx_tasks_journey): %w", err)
	}
	return nil
}

func migrateV15ToV16(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS cost_records (
		id            TEXT PRIMARY KEY,
		task_id       TEXT NOT NULL,
		executor_name TEXT NOT NULL,
		model         TEXT NOT NULL DEFAULT '',
		input_tokens  INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL DEFAULT 0,
		duration_ms   INTEGER NOT NULL DEFAULT 0,
		cost_usd      REAL NOT NULL DEFAULT 0.0,
		started_at    TEXT NOT NULL,
		completed_at  TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrating v15->v16 (cost_records): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_cost_records_task ON cost_records(task_id)`); err != nil {
		return fmt.Errorf("migrating v15->v16 (cost_records index): %w", err)
	}
	return nil
}

func migrateV16ToV17(tx *sql.Tx) error {
	if _, err := tx.Exec(`ALTER TABLE designs ADD COLUMN reviewed_at TEXT`); err != nil {
		return fmt.Errorf("migrating v16->v17 (designs): %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE review_results ADD COLUMN reviewed_at TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("migrating v16->v17 (review_results): %w", err)
	}
	return nil
}

func migrateV17ToV18(tx *sql.Tx) error {
	if _, err := tx.Exec(`ALTER TABLE releases ADD COLUMN reviewed_at TEXT`); err != nil {
		return fmt.Errorf("migrating v17->v18 (releases): %w", err)
	}
	return nil
}

func migrateV18ToV19(tx *sql.Tx) error {
	if _, err := tx.Exec(`ALTER TABLE releases ADD COLUMN labels TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("migrating v18->v19 (releases labels): %w", err)
	}
	return nil
}

func migrateV20ToV21(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS decisions (
		id            TEXT PRIMARY KEY,
		project_id    TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		title         TEXT NOT NULL,
		description   TEXT NOT NULL DEFAULT '',
		decision_type TEXT NOT NULL DEFAULT 'technical'
		              CHECK(decision_type IN ('architectural','feature','technical','process','strategic')),
		status        TEXT NOT NULL DEFAULT 'proposed'
		              CHECK(status IN ('proposed','approved','implemented','rejected','superseded')),
		rationale     TEXT NOT NULL DEFAULT '',
		alternatives  TEXT NOT NULL DEFAULT '[]',
		decided_by    TEXT NOT NULL DEFAULT 'human'
		              CHECK(decided_by IN ('human','agent')),
		impact_level  TEXT NOT NULL DEFAULT '',
		confidence    REAL NOT NULL DEFAULT 0.0,
		created_at    TEXT NOT NULL,
		updated_at    TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrating v20->v21 (decisions): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_decisions_project_id ON decisions(project_id)`); err != nil {
		return fmt.Errorf("migrating v20->v21 (decisions index): %w", err)
	}
	return nil
}

func migrateV21ToV22(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS knowledge_relationships (
		id            TEXT PRIMARY KEY,
		source_id     TEXT NOT NULL,
		source_type   TEXT NOT NULL,
		target_id     TEXT NOT NULL,
		target_type   TEXT NOT NULL,
		relation_type TEXT NOT NULL
		              CHECK(relation_type IN ('supersedes','conflicts_with','influences','parent_child','related')),
		description   TEXT NOT NULL DEFAULT '',
		created_at    TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrating v21->v22 (knowledge_relationships): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_knowledge_rels_source ON knowledge_relationships(source_id)`); err != nil {
		return fmt.Errorf("migrating v21->v22 (knowledge_rels_source index): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_knowledge_rels_target ON knowledge_relationships(target_id)`); err != nil {
		return fmt.Errorf("migrating v21->v22 (knowledge_rels_target index): %w", err)
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS knowledge_history (
		id            TEXT PRIMARY KEY,
		decision_id   TEXT NOT NULL,
		field_changed TEXT NOT NULL,
		old_value     TEXT NOT NULL DEFAULT '',
		new_value     TEXT NOT NULL DEFAULT '',
		changed_by    TEXT NOT NULL DEFAULT '',
		changed_at    TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrating v21->v22 (knowledge_history): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_knowledge_history_decision ON knowledge_history(decision_id)`); err != nil {
		return fmt.Errorf("migrating v21->v22 (knowledge_history index): %w", err)
	}
	return nil
}

func migrateV22ToV23(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS task_queue (
		id               TEXT PRIMARY KEY,
		task_id          TEXT NOT NULL,
		task_spec        BLOB NOT NULL,
		status           TEXT NOT NULL DEFAULT 'pending'
		                 CHECK(status IN ('pending', 'leased', 'completed', 'failed')),
		priority         INTEGER NOT NULL DEFAULT 0,
		leased_at        DATETIME,
		leased_by        TEXT,
		lease_expires_at DATETIME,
		created_at       DATETIME NOT NULL DEFAULT (datetime('now'))
	)`); err != nil {
		return fmt.Errorf("migrating v22->v23 (task_queue): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_task_queue_status
		ON task_queue(status, priority DESC, created_at)`); err != nil {
		return fmt.Errorf("migrating v22->v23 (task_queue status index): %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_task_queue_lease_expiry
		ON task_queue(status, lease_expires_at)`); err != nil {
		return fmt.Errorf("migrating v22->v23 (task_queue lease expiry index): %w", err)
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS gate_checkpoints (
		task_id        TEXT PRIMARY KEY,
		lease_token    TEXT NOT NULL,
		workspace_path TEXT NOT NULL,
		passed_gates   TEXT NOT NULL DEFAULT '[]',
		stage_output   TEXT NOT NULL DEFAULT '{}',
		retry_count    INTEGER NOT NULL DEFAULT 0,
		gate_names     TEXT NOT NULL DEFAULT '[]',
		created_at     TEXT NOT NULL,
		expires_at     TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrating v22->v23 (gate_checkpoints): %w", err)
	}
	return nil
}
