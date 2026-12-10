-- Captured from the committed production opener before the dispatch receipt migration.
CREATE TABLE _weft_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
CREATE TABLE _weft_plugin_weft_local_migrations (
		name        TEXT PRIMARY KEY,
		applied_at  TEXT NOT NULL
	);
CREATE TABLE adhoc_task_guards (
    task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE RESTRICT,
    binding_id TEXT NOT NULL UNIQUE,
    reservation_id TEXT NOT NULL UNIQUE,
    authority_id TEXT NOT NULL,
    authority_locator TEXT NOT NULL,
    run_id TEXT NOT NULL,
    attempt INTEGER NOT NULL CHECK(typeof(attempt)='integer' AND attempt>0),
    lease_token TEXT NOT NULL,
    lease_generation TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    source_root TEXT NOT NULL,
    request_digest TEXT NOT NULL,
    phase TEXT NOT NULL CHECK(phase IN ('reserved','active','closing','held')),
    receipt BLOB NOT NULL
);
CREATE TABLE adhoc_task_receipts (
    operation_id TEXT PRIMARY KEY,
    binding_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    attempt INTEGER NOT NULL CHECK(typeof(attempt)='integer' AND attempt>0),
    lease_generation TEXT NOT NULL,
    kind TEXT NOT NULL,
    request_digest TEXT NOT NULL,
    receipt BLOB NOT NULL,
    committed_at TEXT NOT NULL
);
CREATE TABLE agents (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    last_seen       TEXT NOT NULL,
    tasks_completed INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL
);
CREATE TABLE cost_records (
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
CREATE TABLE decisions (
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
CREATE TABLE design_approval_grandfathers (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 design_id TEXT NOT NULL UNIQUE REFERENCES designs(id) ON DELETE CASCADE,
 approval_source TEXT NOT NULL CHECK(approval_source = 'legacy_grandfathered'),
 cutover_schema_version INTEGER NOT NULL CHECK(cutover_schema_version = 58),
 legacy_review_id TEXT NOT NULL REFERENCES review_results(id),
 design_content_sha TEXT NOT NULL CHECK(length(design_content_sha) = 64),
 design_updated_at TEXT NOT NULL,
 design_author TEXT NOT NULL,
 task_status_at_cutover TEXT NOT NULL,
 task_updated_at_at_cutover TEXT NOT NULL,
 qualified_stage_log_id TEXT NOT NULL DEFAULT '',
 grandfathered_at TEXT NOT NULL
);
CREATE TABLE design_review_attestations (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
 task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
 design_id TEXT NOT NULL REFERENCES designs(id) ON DELETE CASCADE,
 structural_review_id TEXT NOT NULL REFERENCES review_results(id),
 reviewer_id TEXT NOT NULL CHECK(length(trim(reviewer_id)) > 0),
 reviewer_kind TEXT NOT NULL CHECK(reviewer_kind IN ('agent','human')),
 verdict TEXT NOT NULL CHECK(verdict IN ('APPROVED','NEEDS_REVISION')),
 findings_json TEXT NOT NULL,
 design_content_sha TEXT NOT NULL CHECK(length(design_content_sha) = 64),
 design_updated_at TEXT NOT NULL,
 applied_design_updated_at TEXT NOT NULL,
 design_author TEXT NOT NULL,
 task_claimant TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL
);
CREATE TABLE designs (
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
CREATE TABLE epics (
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
CREATE TABLE gate_checkpoints (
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
    execution_id    TEXT NOT NULL DEFAULT '',
    lease_generation TEXT NOT NULL DEFAULT '',
    command_id       TEXT NOT NULL DEFAULT '',
    gate_invocations TEXT NOT NULL DEFAULT '[]'
);
CREATE TABLE interchange_imports (
    envelope_sha256 TEXT PRIMARY KEY,
    format_version  TEXT NOT NULL,
    imported_count  INTEGER NOT NULL CHECK(imported_count >= 0),
    counts_json     TEXT NOT NULL,
    source_map_json TEXT NOT NULL,
    created_at      TEXT NOT NULL
);
CREATE TABLE knowledge_history (
    id            TEXT PRIMARY KEY,
    decision_id   TEXT NOT NULL,
    field_changed TEXT NOT NULL,
    old_value     TEXT NOT NULL DEFAULT '',
    new_value     TEXT NOT NULL DEFAULT '',
    changed_by    TEXT NOT NULL DEFAULT '',
    changed_at    TEXT NOT NULL
);
CREATE TABLE knowledge_relationships (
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
CREATE TABLE pending_escalations (
 pause_id TEXT PRIMARY KEY,
 task_id TEXT NOT NULL,
 project_root TEXT NOT NULL,
 payload_version INTEGER NOT NULL,
 event_json TEXT NOT NULL,
 created_at TEXT NOT NULL,
 consumed_at TEXT
);
CREATE TABLE projects (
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
CREATE TABLE release_dependencies (
    id                     TEXT PRIMARY KEY,
    release_id             TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    depends_on_release_id  TEXT NOT NULL REFERENCES releases(id) ON DELETE CASCADE,
    created_at             TEXT NOT NULL,
    UNIQUE(release_id, depends_on_release_id),
    CHECK(release_id != depends_on_release_id)
);
CREATE TABLE releases (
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
CREATE TABLE review_results (
    id            TEXT PRIMARY KEY,
    task_id       TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    release_id    TEXT,
    review_type   TEXT NOT NULL CHECK(review_type IN ('design','code','plan')),
    verdict       TEXT NOT NULL CHECK(verdict IN ('approved','needs_revision','escalate','rejected','structural_precondition_passed','unable_to_evaluate')),
    findings_json TEXT NOT NULL DEFAULT '[]',
    source_sha    TEXT NOT NULL DEFAULT '',
    reviewed_at   TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    evidence_json TEXT NOT NULL DEFAULT '',
    CHECK(task_id IS NOT NULL OR (review_type = 'code' AND release_id IS NOT NULL AND length(release_id) > 0))
);
CREATE TABLE task_completion_locks (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 locker_id TEXT NOT NULL,
 queue_id TEXT NOT NULL,
 lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
 lease_root TEXT NOT NULL
);
CREATE TABLE task_dependencies (
    id                  TEXT PRIMARY KEY,
    task_id             TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    depends_on_task_id  TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    created_at          TEXT NOT NULL,
    UNIQUE(task_id, depends_on_task_id),
    CHECK(task_id != depends_on_task_id)
);
CREATE TABLE task_progress (
    id         TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    percentage INTEGER NOT NULL CHECK(percentage BETWEEN 0 AND 100),
    notes      TEXT NOT NULL DEFAULT '',
    logged_at  TEXT NOT NULL
);
CREATE TABLE task_queue (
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
    -- appended by v49->v50, before the generation added by v52->v53, so the
    -- fresh column order matches the historical ALTER TABLE ADD COLUMN order.
    terminal_at      DATETIME,
    lease_generation INTEGER NOT NULL DEFAULT 0
                     CHECK(typeof(lease_generation) = 'integer' AND lease_generation >= 0),
    admission_key TEXT,
    admission_digest TEXT,
    run_id TEXT,
    dispatched_at TEXT,
    placement TEXT,
    predecessor_run_id TEXT,
    run_attempt INTEGER CHECK(run_attempt IS NULL OR (typeof(run_attempt)='integer' AND run_attempt>=0))
);
CREATE TABLE task_status_log (
    id          TEXT PRIMARY KEY,
    task_id     TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    from_status TEXT NOT NULL,
    to_status   TEXT NOT NULL,
    changed_by  TEXT NOT NULL,
    changed_at  TEXT NOT NULL,
    reason      TEXT NOT NULL DEFAULT ''
);
CREATE TABLE tasks (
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
CREATE TABLE user_journeys (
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
CREATE TABLE work_logs (
    id         TEXT PRIMARY KEY,
    task_id    TEXT REFERENCES tasks(id) ON DELETE CASCADE,
    agent_name TEXT NOT NULL DEFAULT '',
    event_type TEXT NOT NULL CHECK(event_type IN ('claim','progress','complete','release',
                                                  'quest_new','quest_side','quest_done',
                                                  'quest_switch','quest_lobby','token_usage')),
    summary    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE TABLE work_sessions (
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
CREATE TABLE worker_liveness (
    project_root TEXT PRIMARY KEY,
    worker_id    TEXT NOT NULL,
    last_seen    TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);
CREATE TABLE workspace_assignments (
 id TEXT PRIMARY KEY,
 workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 UNIQUE(workspace_id, project_id)
);
CREATE TABLE workspaces (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL UNIQUE CHECK(length(trim(name)) > 0),
 description TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
);
CREATE INDEX adhoc_task_receipts_binding
    ON adhoc_task_receipts(binding_id,operation_id);
CREATE UNIQUE INDEX adhoc_task_receipts_single_terminal
    ON adhoc_task_receipts(binding_id)
    WHERE kind IN ('complete','fail','escalate');
CREATE INDEX idx_cost_records_task ON cost_records(task_id);
CREATE INDEX idx_decisions_project_id ON decisions(project_id);
CREATE UNIQUE INDEX idx_design_attestations_approved_revision ON design_review_attestations(design_id, design_updated_at) WHERE verdict = 'APPROVED';
CREATE INDEX idx_design_attestations_revision ON design_review_attestations(design_id, design_updated_at, sequence DESC);
CREATE INDEX idx_design_attestations_task ON design_review_attestations(task_id, sequence DESC);
CREATE INDEX idx_epics_project_id ON epics(project_id);
CREATE INDEX idx_knowledge_history_decision ON knowledge_history(decision_id);
CREATE INDEX idx_knowledge_rels_source ON knowledge_relationships(source_id);
CREATE INDEX idx_knowledge_rels_target ON knowledge_relationships(target_id);
CREATE INDEX idx_pending_escalations_delivery
 ON pending_escalations(pause_id) WHERE consumed_at IS NULL;
CREATE INDEX idx_review_results_release
    ON review_results(release_id, review_type, created_at);
CREATE INDEX idx_review_results_task ON review_results(task_id);
CREATE INDEX idx_task_progress_task ON task_progress(task_id);
CREATE UNIQUE INDEX idx_task_queue_admission_key ON task_queue(admission_key) WHERE admission_key IS NOT NULL;
CREATE INDEX idx_task_queue_lease_expiry
    ON task_queue(status, lease_expires_at);
CREATE UNIQUE INDEX idx_task_queue_run_id ON task_queue(run_id) WHERE run_id IS NOT NULL;
CREATE INDEX idx_task_queue_status
    ON task_queue(status, priority DESC, created_at);
CREATE INDEX idx_task_status_log_task ON task_status_log(task_id);
CREATE INDEX idx_tasks_epic ON tasks(epic_id);
CREATE INDEX idx_tasks_journey ON tasks(journey_id);
CREATE INDEX idx_tasks_project_id ON tasks(project_id);
CREATE INDEX idx_work_logs_agent ON work_logs(agent_name);
CREATE INDEX idx_work_logs_task ON work_logs(task_id);
CREATE INDEX idx_work_sessions_agent      ON work_sessions(agent_id);
CREATE INDEX idx_work_sessions_created_at ON work_sessions(created_at DESC);
CREATE INDEX idx_work_sessions_release    ON work_sessions(release_id);
CREATE INDEX idx_work_sessions_repo_root  ON work_sessions(repo_root);
CREATE INDEX idx_work_sessions_task       ON work_sessions(task_id);
CREATE INDEX idx_workspace_assignments_project ON workspace_assignments(project_id);
INSERT INTO _weft_meta(key,value) VALUES('schema_version','61');
INSERT INTO _weft_meta(key,value) VALUES('adhoc_store_id','00000000-0000-4000-8000-000000000061');
