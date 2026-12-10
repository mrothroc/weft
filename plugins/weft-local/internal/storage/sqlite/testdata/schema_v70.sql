CREATE TABLE _weft_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
CREATE TABLE _weft_plugin_weft_local_migrations (
		name        TEXT PRIMARY KEY,
		applied_at  TEXT NOT NULL
	);
CREATE TABLE adhoc_effect_consumptions (
 issuer_id TEXT NOT NULL, reference_id TEXT NOT NULL,
 operation_id TEXT NOT NULL, issuer_epoch TEXT NOT NULL,
 binding_id TEXT NOT NULL, effect_kind TEXT NOT NULL, effect_phase TEXT NOT NULL,
 claims_digest TEXT NOT NULL, request_digest TEXT NOT NULL,
 scope BLOB NOT NULL, outcome TEXT NOT NULL CHECK(outcome IN ('receipt','cancelled')),
 receipt BLOB NOT NULL, committed_at TEXT NOT NULL,
 PRIMARY KEY(issuer_id,reference_id), UNIQUE(issuer_id,operation_id)
);
CREATE TABLE adhoc_issuer_provenance (
 issuer_id TEXT NOT NULL, epoch TEXT NOT NULL, key_id TEXT NOT NULL,
 public_key BLOB NOT NULL, PRIMARY KEY(issuer_id,epoch), UNIQUE(key_id)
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
    receipt BLOB NOT NULL,
issuer_epoch TEXT NOT NULL DEFAULT '',
lease_fingerprint TEXT NOT NULL DEFAULT '',
provider_namespace TEXT NOT NULL DEFAULT '',
store_id TEXT NOT NULL DEFAULT '',
provider_partition TEXT NOT NULL DEFAULT '',
task_lifetime TEXT NOT NULL DEFAULT '',
task_generation TEXT NOT NULL DEFAULT ''
);
CREATE TABLE adhoc_task_incarnations (
 task_id TEXT PRIMARY KEY, lifetime TEXT NOT NULL UNIQUE,
 generation INTEGER NOT NULL CHECK(typeof(generation)='integer' AND generation>0)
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
CREATE TABLE decision_consumption_claims (
 preparation_id TEXT PRIMARY KEY, decision_id TEXT NOT NULL,
 provider_namespace TEXT NOT NULL, repo_root TEXT NOT NULL, task_id TEXT NOT NULL,
 decision_revision TEXT NOT NULL, context_revision TEXT NOT NULL,
 task_revision TEXT NOT NULL, binding BLOB,
 state TEXT NOT NULL CHECK(state IN ('reserved','bound','accepted','released','settled')),
 write_permit INTEGER NOT NULL DEFAULT 0 CHECK(write_permit IN (0,1))
);
CREATE TABLE decision_publication_receipts (
 receipt_id TEXT PRIMARY KEY, provider_namespace TEXT NOT NULL,
 outcome_id TEXT NOT NULL, decision_id TEXT NOT NULL, receipt BLOB NOT NULL,
 UNIQUE(provider_namespace,outcome_id)
);
CREATE TABLE decision_run_authorizations (
 provider_namespace TEXT NOT NULL, repo_root TEXT NOT NULL,
 admission_key TEXT NOT NULL, run_id TEXT NOT NULL,
 PRIMARY KEY(provider_namespace,repo_root,admission_key,run_id),
 UNIQUE(provider_namespace,repo_root,run_id)
);
CREATE TABLE decision_selection_authorizations (
 receipt_id TEXT PRIMARY KEY, provider_namespace TEXT NOT NULL,
 repo_root TEXT NOT NULL, admission_key TEXT NOT NULL, run_id TEXT NOT NULL,
 attempt TEXT NOT NULL, outcome_id TEXT NOT NULL, event_id TEXT NOT NULL,
 sequence TEXT NOT NULL, event_digest TEXT NOT NULL, publication_digest TEXT NOT NULL,
 source BLOB NOT NULL, receipt BLOB NOT NULL,
 UNIQUE(provider_namespace,repo_root,admission_key,run_id,attempt),
 UNIQUE(provider_namespace,event_id), UNIQUE(provider_namespace,outcome_id)
);
CREATE TABLE decision_settlement_receipts (
 authority_id TEXT NOT NULL, scope TEXT NOT NULL, admission_key TEXT NOT NULL,
 run_id TEXT NOT NULL, effect_id TEXT NOT NULL, receipt BLOB NOT NULL,
 PRIMARY KEY(authority_id,scope,admission_key,run_id,effect_id)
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
CREATE TABLE dispatch_lifecycle_handles (
 authority_kind TEXT NOT NULL DEFAULT 'submission' CHECK(authority_kind IN ('submission','task_execution')),
 authority_id TEXT NOT NULL, authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 generation INTEGER NOT NULL CHECK(generation>0), claim_id TEXT NOT NULL,
 handle_token TEXT NOT NULL UNIQUE, binding BLOB NOT NULL, binding_digest TEXT NOT NULL,
 run_id TEXT, provider_namespace TEXT NOT NULL, task_id TEXT NOT NULL,
 owns_task INTEGER NOT NULL DEFAULT 0 CHECK(owns_task IN (0,1)),
 phase TEXT NOT NULL, updated_at TEXT NOT NULL,
 acquisition_id TEXT, expires_at TEXT, session_id TEXT,
 holder_kind TEXT NOT NULL DEFAULT 'none' CHECK(holder_kind IN ('none','scheduler','interactive')),
 claimant TEXT, claimed_at TEXT, occurrence_id TEXT, occurrence_policy BLOB, scheduler_origin BLOB, scheduler_settled INTEGER NOT NULL DEFAULT 0 CHECK(scheduler_settled IN (0,1)),
 PRIMARY KEY(authority_kind,authority_id,authority_scope,operation_key),
 CHECK((authority_kind='submission' AND run_id IS NOT NULL AND acquisition_id IS NULL AND expires_at IS NULL AND session_id IS NULL AND holder_kind='none' AND phase IN ('open','rejecting','rejected','accepted') AND (owns_task=0 OR phase IN ('open','rejecting'))) OR
 (authority_kind='task_execution' AND run_id IS NULL AND acquisition_id=claim_id AND acquisition_id IS NOT NULL AND owns_task=0 AND phase IN ('active','settled','revoked','released') AND
 ((holder_kind='scheduler' AND expires_at IS NOT NULL AND claimant IS NOT NULL AND claimed_at IS NOT NULL) OR
 (holder_kind='interactive' AND phase='active' AND expires_at IS NULL AND claimant IS NOT NULL AND claimed_at IS NOT NULL) OR
 (holder_kind='none' AND phase IN ('settled','released')))))
);
CREATE TABLE dispatch_lifecycle_receipts (
 authority_kind TEXT NOT NULL DEFAULT 'submission' CHECK(authority_kind IN ('submission','task_execution')),
 authority_id TEXT NOT NULL, authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 run_id TEXT, acquisition_id TEXT, subject_id TEXT NOT NULL, effect_slot TEXT NOT NULL,
 effect_kind TEXT NOT NULL, effect_id TEXT NOT NULL UNIQUE, command_digest TEXT NOT NULL,
 applied_generation INTEGER NOT NULL CHECK(applied_generation>0),
 binding BLOB NOT NULL, request_digest TEXT NOT NULL, receipt BLOB NOT NULL, acknowledged_at TEXT NOT NULL,
 PRIMARY KEY(authority_kind,authority_id,authority_scope,operation_key,subject_id,effect_slot),
 CHECK((authority_kind='submission' AND run_id IS NOT NULL AND acquisition_id IS NULL AND subject_id=run_id AND effect_slot=effect_kind AND effect_kind IN ('reopen','restore','abandon','seal_rejected','acceptance','scheduler_transfer','scheduler_feedback','scheduler_cancel')) OR
 (authority_kind='task_execution' AND run_id IS NULL AND acquisition_id IS NOT NULL AND subject_id=acquisition_id AND effect_kind IN ('complete','fail','escalate','progress','workflow_state','gate_evaluation','session_begin','scheduler_cancel') AND
 ((effect_kind IN ('complete','fail','escalate') AND effect_slot='terminal') OR (effect_kind NOT IN ('complete','fail','escalate') AND effect_slot=effect_kind||':'||effect_id))))
);
CREATE TABLE dispatch_session_reservations (
 preparation_id TEXT PRIMARY KEY, request_digest TEXT NOT NULL,
 request BLOB NOT NULL, provider_namespace TEXT NOT NULL,
 task_id TEXT, repo_root TEXT NOT NULL, session_id TEXT UNIQUE,
 ownership_token TEXT UNIQUE,
 reservation_kind TEXT NOT NULL DEFAULT 'work_session' CHECK(reservation_kind IN ('work_session','scheduler_lease')),
 state TEXT NOT NULL, run_id TEXT, abandon_effect_id TEXT UNIQUE,
 scheduler_receipt BLOB,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 CHECK((reservation_kind='work_session' AND task_id IS NOT NULL AND session_id IS NOT NULL AND ownership_token IS NOT NULL AND scheduler_receipt IS NULL AND state IN ('reserved','bound','transferred','released','abandoned') AND
 ((state IN ('bound','transferred','abandoned')) = (run_id IS NOT NULL)) AND ((state='abandoned') = (abandon_effect_id IS NOT NULL))) OR
 (reservation_kind='scheduler_lease' AND session_id IS NULL AND ownership_token IS NULL AND run_id IS NULL AND abandon_effect_id IS NULL AND scheduler_receipt IS NOT NULL AND
 ((state='sealed_no_grant' AND task_id IS NULL) OR (state='granted' AND task_id IS NOT NULL))))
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
CREATE TABLE task_decision_revisions (
 decision_id TEXT NOT NULL, revision TEXT NOT NULL,
 PRIMARY KEY(decision_id,revision)
);
CREATE TABLE task_decisions (
 id TEXT PRIMARY KEY, provider_namespace TEXT NOT NULL, repo_root TEXT NOT NULL,
 task_id TEXT NOT NULL, revision TEXT NOT NULL, outcome_id TEXT NOT NULL,
 created_at TEXT NOT NULL, resolved_at TEXT, worktree_path TEXT NOT NULL,
 consumption_state TEXT NOT NULL CHECK(consumption_state IN ('unclaimed','reserved','accepted','settled')),
 tie_order INTEGER NOT NULL, record BLOB NOT NULL,
 UNIQUE(provider_namespace,repo_root,tie_order)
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
    run_attempt INTEGER CHECK(run_attempt IS NULL OR (typeof(run_attempt)='integer' AND run_attempt>=0)),
    grant_run_contract_version INTEGER CHECK(grant_run_contract_version IS NULL OR grant_run_contract_version IN (1,2)),
    process_drain_hold_required INTEGER NOT NULL DEFAULT 0 CHECK(process_drain_hold_required IN (0,1))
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
CREATE TABLE worker_process_holds (
 hold_id TEXT PRIMARY KEY NOT NULL,
 provider TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 registered_root TEXT NOT NULL,
 host_namespace TEXT NOT NULL,
 queue_id TEXT NOT NULL,
 task_id TEXT NOT NULL,
 run_id TEXT NOT NULL,
 run_attempt INTEGER NOT NULL CHECK(typeof(run_attempt)='integer' AND run_attempt>0),
 execution_id TEXT NOT NULL,
 lease_token TEXT NOT NULL,
 lease_generation INTEGER NOT NULL CHECK(typeof(lease_generation)='integer' AND lease_generation>0),
 retirement_generation INTEGER NOT NULL CHECK(typeof(retirement_generation)='integer' AND retirement_generation>=lease_generation),
 session_id TEXT NOT NULL,
 workspace_id TEXT NOT NULL,
 workspace_root TEXT NOT NULL,
 material_root TEXT NOT NULL,
 hold_revision INTEGER NOT NULL DEFAULT 1 CHECK(typeof(hold_revision)='integer' AND hold_revision>0),
 capacity_state TEXT NOT NULL DEFAULT 'held' CHECK(capacity_state IN ('held','proven_drained','operator_released_unproven')),
 material_state TEXT NOT NULL DEFAULT 'unknown' CHECK(material_state IN ('unknown','proven_drained')),
 held_at TEXT NOT NULL,
 observed_at TEXT,
 binding_json BLOB NOT NULL CHECK(json_valid(binding_json)),
 process_drain_json TEXT NOT NULL CHECK(json_valid(process_drain_json) AND json_extract(process_drain_json,'$.state')='unknown'),
 checkpoint_state TEXT NOT NULL CHECK(checkpoint_state IN ('absent','retained','unavailable')),
 retained_checkpoint_json BLOB,
 retained_checkpoint_digest TEXT,
 retirement_proof_json TEXT CHECK(retirement_proof_json IS NULL OR json_valid(retirement_proof_json)),
 release_operation_id TEXT UNIQUE,
 release_intent_digest TEXT,
 release_audit_id TEXT UNIQUE,
 release_actor TEXT,
 release_actor_source TEXT,
 release_reason TEXT,
 released_at TEXT,
 release_snapshot_json TEXT,
 release_snapshot_digest TEXT,
 release_queue_effect TEXT,
 release_receipt_json TEXT,
 UNIQUE(provider,queue_id,run_id,run_attempt,lease_generation),
 CHECK((checkpoint_state='retained' AND retained_checkpoint_json IS NOT NULL AND json_valid(retained_checkpoint_json) AND retained_checkpoint_digest IS NOT NULL AND length(retained_checkpoint_digest)=64) OR (checkpoint_state IN ('absent','unavailable') AND retained_checkpoint_json IS NULL AND retained_checkpoint_digest IS NULL)),
 CHECK((release_operation_id IS NULL AND release_intent_digest IS NULL AND release_audit_id IS NULL AND release_actor IS NULL AND release_actor_source IS NULL AND release_reason IS NULL AND released_at IS NULL AND release_snapshot_json IS NULL AND release_snapshot_digest IS NULL AND release_queue_effect IS NULL AND release_receipt_json IS NULL)
 OR (capacity_state='operator_released_unproven' AND release_operation_id IS NOT NULL AND release_intent_digest IS NOT NULL AND release_actor IS NOT NULL AND release_actor_source IS NOT NULL AND release_reason IS NOT NULL AND release_snapshot_json IS NOT NULL AND release_snapshot_digest IS NOT NULL AND release_queue_effect IS NOT NULL AND release_receipt_json IS NOT NULL AND length(release_intent_digest)=64 AND release_audit_id IS NOT NULL AND length(trim(release_actor))>0 AND release_actor_source IN ('local_os_project_owner','authenticated_operator') AND length(trim(release_reason))>0 AND released_at IS NOT NULL AND json_valid(release_snapshot_json) AND length(release_snapshot_digest)=64 AND release_queue_effect IN ('requeued','not_runnable','still_held') AND json_valid(release_receipt_json))),
 CHECK((capacity_state='held' AND material_state='unknown' AND release_operation_id IS NULL AND retirement_proof_json IS NULL)
 OR (capacity_state='operator_released_unproven' AND material_state='unknown' AND release_operation_id IS NOT NULL AND retirement_proof_json IS NULL)
 OR (capacity_state='proven_drained' AND material_state='proven_drained' AND release_operation_id IS NULL AND retirement_proof_json IS NOT NULL))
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
CREATE UNIQUE INDEX adhoc_effect_single_terminal ON adhoc_effect_consumptions(issuer_id,binding_id)
 WHERE outcome='receipt' AND effect_kind IN ('complete','fail','escalate') AND effect_phase<>'refused';
CREATE INDEX adhoc_task_receipts_binding
    ON adhoc_task_receipts(binding_id,operation_id);
CREATE UNIQUE INDEX adhoc_task_receipts_single_terminal
    ON adhoc_task_receipts(binding_id)
    WHERE kind IN ('complete','fail','escalate');
CREATE UNIQUE INDEX decision_claim_active_question ON decision_consumption_claims(decision_id) WHERE state IN ('reserved','bound','accepted');
CREATE UNIQUE INDEX decision_claim_active_task ON decision_consumption_claims(task_id) WHERE state IN ('reserved','bound','accepted');
CREATE UNIQUE INDEX decision_outcome ON task_decisions(provider_namespace,outcome_id) WHERE outcome_id<>'';
CREATE INDEX decision_task_history ON task_decisions(provider_namespace,repo_root,task_id,created_at,tie_order);
CREATE UNIQUE INDEX dispatch_execution_task_head ON dispatch_lifecycle_handles(task_id) WHERE authority_kind='task_execution';
CREATE UNIQUE INDEX dispatch_lifecycle_task_owner ON dispatch_lifecycle_handles(task_id) WHERE owns_task=1;
CREATE INDEX dispatch_receipt_run ON dispatch_lifecycle_receipts(run_id,effect_kind) WHERE authority_kind='submission';
CREATE UNIQUE INDEX dispatch_reservation_slot ON dispatch_session_reservations(task_id,repo_root)
 WHERE reservation_kind='work_session' AND state IN ('reserved','bound');
CREATE INDEX dispatch_scheduler_due ON dispatch_lifecycle_handles(provider_namespace,json_extract(binding,'$.repo_root'),run_id)
 WHERE authority_kind='submission' AND scheduler_origin IS NOT NULL AND scheduler_settled=0 AND phase<>'rejected';
CREATE INDEX dispatch_scheduler_expiry ON dispatch_lifecycle_handles(expires_at,task_id) WHERE authority_kind='task_execution' AND holder_kind='scheduler';
CREATE INDEX dispatch_scheduler_source ON dispatch_lifecycle_receipts(json_extract(binding,'$.task_id'),json_extract(receipt,'$.source.acquisition_id')) WHERE authority_kind='submission' AND effect_kind='scheduler_transfer';
CREATE INDEX dispatch_submission_run ON dispatch_lifecycle_handles(run_id) WHERE authority_kind='submission';
CREATE INDEX dispatch_submission_task ON dispatch_lifecycle_handles(task_id,run_id) WHERE authority_kind='submission';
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
CREATE INDEX process_holds_capacity ON worker_process_holds(provider,worker_id,capacity_state);
CREATE INDEX process_holds_material ON worker_process_holds(provider,host_namespace,material_state,material_root);
CREATE INDEX process_holds_task ON worker_process_holds(task_id,material_state);
CREATE TRIGGER adhoc_task_incarnation_create AFTER INSERT ON tasks BEGIN
 INSERT INTO adhoc_task_incarnations(task_id,lifetime,generation) VALUES(NEW.id,lower(hex(randomblob(16))),1)
 ON CONFLICT(task_id) DO UPDATE SET lifetime=excluded.lifetime,generation=generation+1;
END;
CREATE TRIGGER decision_claim_question_delete BEFORE DELETE ON task_decisions
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=OLD.task_id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;
CREATE TRIGGER decision_claim_question_insert BEFORE INSERT ON task_decisions
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=NEW.task_id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;
CREATE TRIGGER decision_claim_question_update BEFORE UPDATE ON task_decisions
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=OLD.task_id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;
CREATE TRIGGER decision_claim_session_insert BEFORE INSERT ON work_sessions
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=NEW.task_id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;
CREATE TRIGGER decision_claim_task_delete BEFORE DELETE ON tasks
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=OLD.id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;
CREATE TRIGGER decision_claim_task_update BEFORE UPDATE ON tasks
 WHEN EXISTS(SELECT 1 FROM decision_consumption_claims c WHERE c.task_id=OLD.id AND c.state IN ('reserved','bound','accepted') AND c.write_permit=0)
 BEGIN SELECT RAISE(ABORT,'native_decision_claim'); END;
CREATE TRIGGER dispatch_task_delete_guard BEFORE DELETE ON tasks
WHEN EXISTS (SELECT 1 FROM dispatch_lifecycle_handles h
             WHERE h.task_id=OLD.id AND (h.owns_task=1 OR (h.authority_kind='task_execution' AND h.holder_kind<>'none')))
 OR EXISTS (
   SELECT 1 FROM dispatch_session_reservations r WHERE r.task_id=OLD.id AND (
     r.state IN ('reserved','bound') OR
     (r.state='transferred' AND (
       EXISTS (SELECT 1 FROM work_sessions s
               WHERE s.id=r.session_id AND s.status='active') OR
       EXISTS (SELECT 1 FROM task_queue q
               WHERE q.task_id=OLD.id AND q.run_id=r.run_id
                 AND q.status IN ('pending','leased'))
     ))
   )
 )
BEGIN SELECT RAISE(ABORT,'dispatch_lifecycle_busy'); END;
INSERT INTO _weft_meta(key,value) VALUES('adhoc_store_id','467a79b2-296a-4935-8889-1e22483771c9');
INSERT INTO _weft_meta(key,value) VALUES('design_attestation_cutover_v58','{"kind":"design_attestation_cutover","version":1,"schema_version":58,"mode":"fresh","created_at":"2026-11-03T00:20:31.660343000Z","enrolled_count":0}');
INSERT INTO _weft_meta(key,value) VALUES('schema_version','70');
