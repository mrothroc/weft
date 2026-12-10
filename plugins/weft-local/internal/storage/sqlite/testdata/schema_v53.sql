-- Frozen v53: v52 fixture plus the real generation DDL at 2a5f79bd2.
-- Independent of the data-only v53-to-v54 repair.
CREATE TABLE IF NOT EXISTS _weft_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS interchange_imports (
    envelope_sha256 TEXT PRIMARY KEY,
    format_version  TEXT NOT NULL,
    imported_count  INTEGER NOT NULL CHECK(imported_count >= 0),
    counts_json     TEXT NOT NULL,
    source_map_json TEXT NOT NULL,
    created_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS projects (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','archived')),
    priority     TEXT NOT NULL DEFAULT 'medium'
                 CHECK(priority IN ('critical','high','medium','low')),
    -- per-project workflow process name. Empty string is the sentinel for
    -- "use the global default process" — resolver (internal/process.ProcessResolver)
    -- interprets it via process.FallbackProcessName. No CHECK constraint: process
    -- names are user-defined (bundled + custom YAML); resolver owns validation.
    -- Mirrors the host's v20->v21 column (internal/storage/sqlite/schema.go).
    process_name TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS releases (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'planned'
                CHECK(status IN ('planned','in_progress','deployed','cancelled','archived')),
    reviewed_at TEXT,
    labels      TEXT NOT NULL DEFAULT '',
    source_sha  TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    UNIQUE(project_id, name)
);

CREATE TABLE IF NOT EXISTS epics (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'planned'
                        CHECK(status IN ('active','completed','cancelled','on_hold','planned')),
    priority            INTEGER NOT NULL DEFAULT 5 CHECK(priority BETWEEN 1 AND 10),
    due_date            TEXT,
    acceptance_criteria TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS user_journeys (
    id          TEXT PRIMARY KEY,
    epic_id     TEXT REFERENCES epics(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'active'
                CHECK(status IN ('active','completed','cancelled','on_hold')),
    priority    INTEGER NOT NULL DEFAULT 5 CHECK(priority BETWEEN 1 AND 10),
    due_date    TEXT,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tasks (
    id              TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    epic_id         TEXT REFERENCES epics(id) ON DELETE SET NULL,
    journey_id      TEXT REFERENCES user_journeys(id) ON DELETE SET NULL,
    release_id      TEXT REFERENCES releases(id) ON DELETE SET NULL,
    title           TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    acceptance_criteria TEXT NOT NULL DEFAULT '',
    -- status no longer carries a closed CHECK enum. Validation lives in Go via
    -- model.IsTaskStatus + the per-project process state machine, which are
    -- regenerated from the canonical sdlc-contract/workflows/software-engineering.yaml.
    -- Matches the deliberate host omission at internal/storage/sqlite/schema.go.
    status          TEXT NOT NULL DEFAULT 'todo',
    priority        TEXT NOT NULL DEFAULT 'medium'
                    CHECK(priority IN ('critical','high','medium','low')),
    assigned_to     TEXT NOT NULL DEFAULT '',
    claimed_by      TEXT NOT NULL DEFAULT '',
    claimed_at      TEXT,
    -- worker-runtime completion lock; empty = unlocked.
    locked_by       TEXT NOT NULL DEFAULT '',
    estimated_hours REAL NOT NULL DEFAULT 0
                    CHECK(estimated_hours >= 0),
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    completed_at    TEXT,
    CHECK(status != 'claimed' OR (trim(claimed_by) != '' AND claimed_at IS NOT NULL)),
    CHECK(status != 'in_progress' OR trim(claimed_by) != ''),
    CHECK(status != 'completed' OR (completed_at IS NOT NULL AND trim(claimed_by) = '' AND claimed_at IS NULL))
);

CREATE INDEX IF NOT EXISTS idx_tasks_project_id ON tasks(project_id);
CREATE INDEX IF NOT EXISTS idx_epics_project_id ON epics(project_id);
CREATE INDEX IF NOT EXISTS idx_tasks_epic ON tasks(epic_id);
CREATE INDEX IF NOT EXISTS idx_tasks_journey ON tasks(journey_id);

CREATE TABLE IF NOT EXISTS task_progress (
    id         TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    percentage INTEGER NOT NULL CHECK(percentage BETWEEN 0 AND 100),
    notes      TEXT NOT NULL DEFAULT '',
    logged_at  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_task_progress_task ON task_progress(task_id);

CREATE TABLE IF NOT EXISTS task_status_log (
    id          TEXT PRIMARY KEY,
    task_id     TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    from_status TEXT NOT NULL,
    to_status   TEXT NOT NULL,
    changed_by  TEXT NOT NULL,
    changed_at  TEXT NOT NULL,
    reason      TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_task_status_log_task ON task_status_log(task_id);

CREATE TABLE IF NOT EXISTS task_queue (
    id               TEXT PRIMARY KEY,
    task_id          TEXT NOT NULL,
    task_spec        BLOB NOT NULL,
    status           TEXT NOT NULL DEFAULT 'pending'
                     CHECK(status IN ('pending', 'leased', 'completed', 'failed')),
    priority         INTEGER NOT NULL DEFAULT 0,
    leased_at        DATETIME,
    leased_by        TEXT,
    lease_expires_at DATETIME,
    project_root     TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    terminal_at      DATETIME
);

CREATE INDEX IF NOT EXISTS idx_task_queue_status
    ON task_queue(status, priority DESC, created_at);
CREATE INDEX IF NOT EXISTS idx_task_queue_lease_expiry
    ON task_queue(status, lease_expires_at);

CREATE TABLE IF NOT EXISTS agents (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    last_seen       TEXT NOT NULL,
    tasks_completed INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS work_logs (
    id         TEXT PRIMARY KEY,
    task_id    TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    agent_name TEXT NOT NULL DEFAULT '',
    event_type TEXT NOT NULL CHECK(event_type IN ('claim','progress','complete','release',
                                                  'quest_new','quest_side','quest_done',
                                                  'quest_switch','quest_lobby','token_usage')),
    summary    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_work_logs_task ON work_logs(task_id);
CREATE INDEX IF NOT EXISTS idx_work_logs_agent ON work_logs(agent_name);

CREATE TABLE IF NOT EXISTS designs (
    id          TEXT PRIMARY KEY,
    task_id     TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    content     TEXT NOT NULL,
    author      TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'draft'
                CHECK(status IN ('draft','approved','rejected')),
    reviewed_at TEXT,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS task_dependencies (
    id                  TEXT PRIMARY KEY,
    task_id             TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    depends_on_task_id  TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    created_at          TEXT NOT NULL,
    UNIQUE(task_id, depends_on_task_id),
    CHECK(task_id != depends_on_task_id)
);

CREATE TABLE IF NOT EXISTS release_dependencies (
    id                     TEXT PRIMARY KEY,
    release_id             TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    depends_on_release_id  TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    created_at             TEXT NOT NULL,
    UNIQUE(release_id, depends_on_release_id),
    CHECK(release_id != depends_on_release_id)
);

CREATE TABLE IF NOT EXISTS review_results (
    id            TEXT PRIMARY KEY,
    task_id       TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    release_id    TEXT,
    review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
    verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','escalate','rejected')),
    findings_json TEXT NOT NULL DEFAULT '[]',
    source_sha    TEXT NOT NULL DEFAULT '',
    reviewed_at   TEXT NOT NULL,
    created_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_review_results_task ON review_results(task_id);
CREATE INDEX IF NOT EXISTS idx_review_results_release
    ON review_results(release_id, review_type, created_at);

CREATE TABLE IF NOT EXISTS cost_records (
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
);

CREATE INDEX IF NOT EXISTS idx_cost_records_task ON cost_records(task_id);

CREATE TABLE IF NOT EXISTS gate_checkpoints (
    task_id        TEXT PRIMARY KEY,
    lease_token    TEXT NOT NULL,
    workspace_path TEXT NOT NULL,
    workspace_uri  TEXT NOT NULL DEFAULT '',
    passed_gates   TEXT NOT NULL DEFAULT '[]',
    stage_output   TEXT NOT NULL DEFAULT '{}',
    retry_count    INTEGER NOT NULL DEFAULT 0,
    gate_names     TEXT NOT NULL DEFAULT '[]',
    created_at     TEXT NOT NULL,
    expires_at     TEXT NOT NULL,
    -- listed last, not beside the lease columns, so the column order of a
    -- fresh store matches the order ALTER TABLE ADD COLUMN produces on the
    -- v50->v51 upgrade of an existing store.
    required_engine TEXT NOT NULL DEFAULT '',
    model           TEXT NOT NULL DEFAULT '',
    execution_id    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS decisions (
    id            TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    title         TEXT NOT NULL,
    description   TEXT NOT NULL DEFAULT '',
    decision_type TEXT NOT NULL DEFAULT 'technical'
                  CHECK(decision_type IN ('architectural','feature','technical','process','strategic')),
    status        TEXT NOT NULL DEFAULT 'proposed'
                  CHECK(status IN ('proposed','approved','implemented','rejected','superseded')),
    superseded_by TEXT NOT NULL DEFAULT '',
    rationale     TEXT NOT NULL DEFAULT '',
    alternatives  TEXT NOT NULL DEFAULT '[]',
    decided_by    TEXT NOT NULL DEFAULT 'human'
                  CHECK(decided_by IN ('human','agent')),
    impact_level  TEXT NOT NULL DEFAULT '',
    confidence    REAL NOT NULL DEFAULT 0.0,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_decisions_project_id ON decisions(project_id);

CREATE TABLE IF NOT EXISTS knowledge_relationships (
    id            TEXT PRIMARY KEY,
    source_id     TEXT NOT NULL,
    source_type   TEXT NOT NULL,
    target_id     TEXT NOT NULL,
    target_type   TEXT NOT NULL,
    relation_type TEXT NOT NULL
                  CHECK(relation_type IN ('supersedes','conflicts_with','influences','parent_child','related')),
    description   TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_knowledge_rels_source ON knowledge_relationships(source_id);
CREATE INDEX IF NOT EXISTS idx_knowledge_rels_target ON knowledge_relationships(target_id);

CREATE TABLE IF NOT EXISTS knowledge_history (
    id            TEXT PRIMARY KEY,
    decision_id   TEXT NOT NULL,
    field_changed TEXT NOT NULL,
    old_value     TEXT NOT NULL DEFAULT '',
    new_value     TEXT NOT NULL DEFAULT '',
    changed_by    TEXT NOT NULL DEFAULT '',
    changed_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_knowledge_history_decision ON knowledge_history(decision_id);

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


CREATE TABLE IF NOT EXISTS workspaces (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL UNIQUE CHECK(length(trim(name)) > 0),
 description TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS workspace_assignments (
 id TEXT PRIMARY KEY,
 workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 UNIQUE(workspace_id, project_id)
);
CREATE INDEX IF NOT EXISTS idx_workspace_assignments_project ON workspace_assignments(project_id);

CREATE TABLE IF NOT EXISTS worker_liveness (
    project_root TEXT PRIMARY KEY,
    worker_id    TEXT NOT NULL,
    last_seen    TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);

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

INSERT INTO _weft_meta(key,value) VALUES('schema_version','53');

ALTER TABLE task_queue ADD COLUMN lease_generation INTEGER NOT NULL DEFAULT 0 CHECK(typeof(lease_generation) = 'integer' AND lease_generation >= 0);
ALTER TABLE gate_checkpoints ADD COLUMN lease_generation TEXT NOT NULL DEFAULT '';
INSERT INTO projects(id,name,created_at,updated_at) VALUES('repair-project','repair','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO tasks(id,project_id,title,status,created_at,updated_at,completed_at) VALUES('completed','repair-project','completed','completed','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-02T00:00:00.000000000Z');
INSERT INTO tasks(id,project_id,title,status,created_at,updated_at,completed_at) VALUES('blocked','repair-project','blocked','blocked','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z',NULL);
INSERT INTO tasks(id,project_id,title,status,created_at,updated_at,completed_at) VALUES('cancelled','repair-project','cancelled','cancelled','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z',NULL);
INSERT INTO tasks(id,project_id,title,status,created_at,updated_at,completed_at) VALUES('duplicate','repair-project','duplicate','todo','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z',NULL);
INSERT INTO tasks(id,project_id,title,status,created_at,updated_at,completed_at) VALUES('active','repair-project','active','todo','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z',NULL);
INSERT INTO tasks(id,project_id,title,status,created_at,updated_at,completed_at) VALUES('old-enqueue','repair-project','old-enqueue','blocked','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z',NULL);
INSERT INTO tasks(id,project_id,title,status,created_at,updated_at,completed_at) VALUES('old-redispatch','repair-project','old-redispatch','escalated','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z',NULL);
INSERT INTO work_sessions(id,agent_id,task_id,repo_root,execution_source,metadata_json,started_at,created_at,updated_at) VALUES('completed','repair-agent','completed','/repair','daemon.enqueue','{}','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO work_sessions(id,agent_id,task_id,repo_root,execution_source,metadata_json,started_at,created_at,updated_at) VALUES('blocked','repair-agent','blocked','/repair','daemon.enqueue','{}','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO work_sessions(id,agent_id,task_id,repo_root,execution_source,metadata_json,started_at,created_at,updated_at) VALUES('cancelled','repair-agent','cancelled','/repair','daemon.enqueue','{}','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO work_sessions(id,agent_id,task_id,repo_root,execution_source,metadata_json,started_at,created_at,updated_at) VALUES('duplicate-old','repair-agent','duplicate','/repair','daemon.enqueue','{}','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO work_sessions(id,agent_id,task_id,repo_root,execution_source,metadata_json,started_at,created_at,updated_at) VALUES('duplicate-new','repair-agent','duplicate','/repair','daemon.redispatch','{"previous_work_session_id": "duplicate-old"}','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO work_sessions(id,agent_id,task_id,repo_root,execution_source,metadata_json,started_at,created_at,updated_at) VALUES('active','repair-agent','active','/repair','daemon.enqueue','{}','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO work_sessions(id,agent_id,task_id,repo_root,execution_source,metadata_json,started_at,created_at,updated_at) VALUES('old-enqueue','repair-agent','old-enqueue','/repair','daemon.enqueue','{}','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO work_sessions(id,agent_id,task_id,repo_root,execution_source,metadata_json,started_at,created_at,updated_at) VALUES('old-redispatch','repair-agent','old-redispatch','/repair','daemon.redispatch','{}','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');
INSERT INTO task_queue(id,task_id,task_spec,status,project_root,terminal_at,lease_generation,leased_by,lease_expires_at) VALUES('queue-completed','completed','{"task_spec": {"context": {"extra": {"work_session_id": "completed"}}}}','completed','/repair','2026-01-02T00:00:00.000000000Z',7,'repair-worker','2099-01-01T00:00:00.000000000Z');
INSERT INTO task_queue(id,task_id,task_spec,status,project_root,terminal_at,lease_generation,leased_by,lease_expires_at) VALUES('queue-blocked','blocked','{"task_spec": {"context": {"extra": {"work_session_id": "blocked"}}}}','failed','/repair','2026-01-02T00:00:00.000000000Z',7,'repair-worker','2099-01-01T00:00:00.000000000Z');
INSERT INTO task_queue(id,task_id,task_spec,status,project_root,terminal_at,lease_generation,leased_by,lease_expires_at) VALUES('queue-cancelled','cancelled','{"task_spec": {"context": {"extra": {"work_session_id": "cancelled"}}}}','failed','/repair','2026-01-02T00:00:00.000000000Z',7,'repair-worker','2099-01-01T00:00:00.000000000Z');
INSERT INTO task_queue(id,task_id,task_spec,status,project_root,terminal_at,lease_generation,leased_by,lease_expires_at) VALUES('queue-active','active','{"task_spec": {"context": {"extra": {"work_session_id": "active"}}}}','leased','/repair',NULL,7,'repair-worker','2099-01-01T00:00:00.000000000Z');
INSERT INTO gate_checkpoints(task_id,lease_token,workspace_path,created_at,expires_at,lease_generation) VALUES('active','queue-active','/workspace','2026-01-01T00:00:00.000000000Z','2099-01-01T00:00:00.000000000Z','7');
INSERT INTO work_sessions(id,agent_id,repo_root,execution_source,started_at,created_at,updated_at) VALUES('manual','repair-agent','/expected-preservation','manual','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z');

-- These unlinked reservations may still belong to an unbounded request.
UPDATE work_sessions SET started_at=strftime('%Y-%m-%dT%H:%M:%S.000000000Z','now','-48 hours'),created_at=strftime('%Y-%m-%dT%H:%M:%S.000000000Z','now','-48 hours'),updated_at=strftime('%Y-%m-%dT%H:%M:%S.000000000Z','now','-48 hours') WHERE id IN ('old-enqueue','old-redispatch');
