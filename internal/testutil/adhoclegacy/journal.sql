-- Frozen pre-reference admission/lease DDL. Keep independent of fresh DDL.

CREATE TABLE IF NOT EXISTS _dispatch_admission_meta (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS dispatch_admissions (
    authority_scope TEXT NOT NULL,
    operation_key TEXT NOT NULL,
    operation_kind TEXT NOT NULL,
    input_digest TEXT NOT NULL,
    provider_admission_key TEXT NOT NULL UNIQUE,
    run_id TEXT NOT NULL UNIQUE,
    predecessor_run_id TEXT,
    placement TEXT NOT NULL,
    dispatched_at TEXT,
    frozen_request BLOB NOT NULL,
    session_ref TEXT NOT NULL,
    PRIMARY KEY(authority_scope, operation_key)
);

CREATE TABLE IF NOT EXISTS adhoc_run_epochs (
    run_id TEXT PRIMARY KEY REFERENCES dispatch_admissions(run_id),
    attempt_counter INTEGER NOT NULL DEFAULT 0
        CHECK(typeof(attempt_counter)='integer' AND attempt_counter>=0),
    generation_counter INTEGER NOT NULL DEFAULT 0
        CHECK(typeof(generation_counter)='integer' AND generation_counter>=0)
);

CREATE TABLE IF NOT EXISTS adhoc_grants (
    lease_token TEXT PRIMARY KEY,
    authority_id TEXT NOT NULL,
    run_id TEXT NOT NULL REFERENCES adhoc_run_epochs(run_id),
    attempt INTEGER NOT NULL CHECK(typeof(attempt)='integer' AND attempt>0),
    generation INTEGER NOT NULL CHECK(typeof(generation)='integer' AND generation>0),
    owner_id TEXT NOT NULL,
    source_root TEXT NOT NULL,
    task_ref TEXT,
    state TEXT NOT NULL CHECK(state IN
        ('acquiring','active','settling','revoking','revoked','declined','terminal')),
    granted_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    ttl_ns INTEGER NOT NULL CHECK(typeof(ttl_ns)='integer' AND ttl_ns>0),
    cadence_ns INTEGER NOT NULL CHECK(typeof(cadence_ns)='integer' AND cadence_ns>0),
    terminal_operation_id TEXT,
    UNIQUE(run_id,attempt)
);
CREATE UNIQUE INDEX IF NOT EXISTS adhoc_grants_unresolved_run
    ON adhoc_grants(run_id)
    WHERE state IN ('acquiring','active','settling','revoking');
CREATE INDEX IF NOT EXISTS adhoc_grants_expiry ON adhoc_grants(state,expires_at);

CREATE TABLE IF NOT EXISTS adhoc_task_bindings (
    binding_id TEXT PRIMARY KEY,
    lease_token TEXT NOT NULL REFERENCES adhoc_grants(lease_token),
    plugin_owner TEXT NOT NULL,
    plugin_store_id TEXT NOT NULL,
    task_ref TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    phase TEXT NOT NULL CHECK(phase IN
        ('requested','reserved','active','close_pending','closed','held')),
    reservation_id TEXT,
    reservation_digest TEXT,
    plugin_receipt BLOB,
    drain_receipt BLOB,
    last_error TEXT,
    UNIQUE(plugin_owner,plugin_store_id,task_ref,lease_token)
);
CREATE UNIQUE INDEX IF NOT EXISTS adhoc_task_bindings_unresolved_task
    ON adhoc_task_bindings(plugin_owner,plugin_store_id,task_ref)
    WHERE phase<>'closed';

CREATE TABLE IF NOT EXISTS adhoc_operations (
    operation_id TEXT PRIMARY KEY,
    lease_token TEXT NOT NULL REFERENCES adhoc_grants(lease_token),
    run_id TEXT NOT NULL,
    attempt INTEGER NOT NULL CHECK(typeof(attempt)='integer' AND attempt>0),
    generation INTEGER NOT NULL CHECK(typeof(generation)='integer' AND generation>0),
    kind TEXT NOT NULL,
    request_digest TEXT NOT NULL,
    payload BLOB NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('pending','confirmed','refused','uncertain')),
    receipt BLOB,
    created_at TEXT NOT NULL,
    confirmed_at TEXT
);
CREATE INDEX IF NOT EXISTS adhoc_operations_grant
    ON adhoc_operations(lease_token,generation,operation_id);
CREATE UNIQUE INDEX IF NOT EXISTS adhoc_operations_single_terminal
    ON adhoc_operations(lease_token)
    WHERE kind IN ('complete','fail','escalate');

CREATE TABLE IF NOT EXISTS adhoc_execution_drains (
    execution_id TEXT PRIMARY KEY,
    lease_token TEXT NOT NULL REFERENCES adhoc_grants(lease_token),
    runner_pid INTEGER NOT NULL CHECK(typeof(runner_pid)='integer' AND runner_pid>0),
    runner_start_identity TEXT NOT NULL,
    phase TEXT NOT NULL CHECK(phase IN
        ('not_started','launch_pending','running','draining','drained','unknown')),
    owned_processes BLOB,
    drain_receipt BLOB,
    updated_at TEXT NOT NULL
);

INSERT INTO _dispatch_admission_meta VALUES('schema_version','2'),('authority_id','legacy-authority');
INSERT INTO dispatch_admissions(authority_scope,operation_key,operation_kind,input_digest,provider_admission_key,run_id,placement,frozen_request,session_ref)
 VALUES('legacy','archival-operation','enqueue','archival-input','archival-admission','archival-run','adhoc',X'7b7d','archival-session');
INSERT INTO adhoc_run_epochs VALUES('archival-run',1,1);
INSERT INTO adhoc_grants(lease_token,authority_id,run_id,attempt,generation,owner_id,source_root,task_ref,state,granted_at,expires_at,ttl_ns,cadence_ns)
 VALUES('archival-token','legacy-authority','archival-run',1,1,'archival-owner','/legacy-source','archival-task','revoked','2026-10-01T00:00:00.000000000Z','2026-10-01T00:01:00.000000000Z',60000000000,1000000000);
INSERT INTO adhoc_task_bindings(binding_id,lease_token,plugin_owner,plugin_store_id,task_ref,actor_id,phase)
 VALUES('archival-binding','archival-token','provider','archival-store','archival-task','archival-actor','closed');
INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,receipt,created_at,confirmed_at)
 VALUES('archival-progress','archival-token','archival-run',1,1,'progress','archival-digest',X'7b7d','confirmed',X'7b7d','2026-10-01T00:00:00.000000000Z','2026-10-01T00:00:01.000000000Z');
INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,drain_receipt,updated_at)
 VALUES('archival-execution','archival-token',1,'archival-runner','drained','{"nonce":"archival-execution","not_started":true}','2026-10-01T00:00:01.000000000Z');
