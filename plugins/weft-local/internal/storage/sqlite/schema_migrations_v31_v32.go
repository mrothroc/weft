package sqlite

import (
	"database/sql"
	"fmt"
)

// workSessionsSchemaDDL is the canonical fresh-DB DDL for the
// current work_sessions table. It is appended onto the main `schema` constant
// in schema.go. The historical v31->v32 migration below still creates the two
// child tables that existed at that version; v43->v44 removes them.
//
// Domain-neutral: the only CHECK constraint is on work_sessions.status
// (active / ended / abandoned / revoked / cancelled).
const workSessionsSchemaDDL = `
-- Work-session table. Domain-neutral
-- record that an agent began working on one or more target work-items with
-- the workspace baseline.
CREATE TABLE IF NOT EXISTS work_sessions (
    id                TEXT PRIMARY KEY,
    agent_id          TEXT NOT NULL,
    task_id           TEXT NOT NULL DEFAULT '',
    release_id        TEXT NOT NULL DEFAULT '',
    repo_root         TEXT NOT NULL DEFAULT '',
    baseline_git_sha  TEXT NOT NULL DEFAULT '',
    dirty_tree_hash   TEXT NOT NULL DEFAULT '',
    execution_source  TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'active'
                      CHECK(status IN ('active','ended','abandoned','revoked','cancelled')),
    metadata_json     TEXT NOT NULL DEFAULT '{}',
    started_at        TEXT NOT NULL,
    ended_at          TEXT,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_work_sessions_agent      ON work_sessions(agent_id);
CREATE INDEX IF NOT EXISTS idx_work_sessions_task       ON work_sessions(task_id);
CREATE INDEX IF NOT EXISTS idx_work_sessions_release    ON work_sessions(release_id);
CREATE INDEX IF NOT EXISTS idx_work_sessions_repo_root  ON work_sessions(repo_root);
-- A descending index on created_at supports the list path ORDER BY
-- created_at DESC, id DESC. Lives in the fresh-DB DDL so brand-new
-- databases get the index without going through the v32->v33 migration.
-- See migrateV32ToV33 for the in-place migration.
CREATE INDEX IF NOT EXISTS idx_work_sessions_created_at ON work_sessions(created_at DESC);

`

// migrateV31ToV32 adds the work-session provenance tables. Three tables
// (work_sessions + work_session_primer_refs
// + work_session_waivers) capture per-agent session start/end state with
// generic primer-reference and waiver child collections.
//
// Strictly additive: every statement uses CREATE TABLE IF NOT EXISTS /
// CREATE INDEX IF NOT EXISTS so reopening an already-migrated database is
// a no-op. The DDL mirrors the canonical block in the schema constant in
// schema.go; the migration is idempotent + reversible (the migration-replay
// test in schema_test.go::TestMigration_V31ToV32AddsWorkSessions drops the
// tables, resets the version, and asserts the auto-migration restores the
// schema).
//
// The statements below are the canonical DDL for these tables; the former
// documentary .sql copy of them was retired.
//
// This function lives in a dedicated file (not in schema.go) to keep
// schema.go under the per-file line cap enforced by lint-file-length.
func migrateV31ToV32(tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS work_sessions (
			id                TEXT PRIMARY KEY,
			agent_id          TEXT NOT NULL,
			task_id           TEXT NOT NULL DEFAULT '',
			release_id        TEXT NOT NULL DEFAULT '',
			repo_root         TEXT NOT NULL DEFAULT '',
			baseline_git_sha  TEXT NOT NULL DEFAULT '',
			dirty_tree_hash   TEXT NOT NULL DEFAULT '',
			execution_source  TEXT NOT NULL DEFAULT '',
			status            TEXT NOT NULL DEFAULT 'active'
			                  CHECK(status IN ('active','ended','abandoned')),
			metadata_json     TEXT NOT NULL DEFAULT '{}',
			started_at        TEXT NOT NULL,
			ended_at          TEXT,
			created_at        TEXT NOT NULL,
			updated_at        TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_work_sessions_agent   ON work_sessions(agent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_work_sessions_task    ON work_sessions(task_id)`,
		`CREATE INDEX IF NOT EXISTS idx_work_sessions_release ON work_sessions(release_id)`,
		`CREATE TABLE IF NOT EXISTS work_session_primer_refs (
			id          TEXT PRIMARY KEY,
			session_id  TEXT NOT NULL REFERENCES work_sessions(id) ON DELETE CASCADE,
			kind        TEXT NOT NULL,
			ref         TEXT NOT NULL,
			attached_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_work_session_primer_refs_session ON work_session_primer_refs(session_id)`,
		`CREATE TABLE IF NOT EXISTS work_session_waivers (
			id          TEXT PRIMARY KEY,
			session_id  TEXT NOT NULL REFERENCES work_sessions(id) ON DELETE CASCADE,
			kind        TEXT NOT NULL,
			actor       TEXT NOT NULL,
			reason      TEXT NOT NULL,
			attached_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_work_session_waivers_session ON work_session_waivers(session_id)`,
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return fmt.Errorf("migrating v31->v32 (work sessions): %w", err)
		}
	}
	return nil
}
