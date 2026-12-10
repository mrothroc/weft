-- Host journal DDL captured from committed pre-receipt host schema.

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

CREATE TABLE IF NOT EXISTS dispatch_enqueue_submissions (
 run_id TEXT PRIMARY KEY, authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 operation_kind TEXT NOT NULL, input_digest TEXT NOT NULL, session_ref TEXT NOT NULL,
 provider_admission_key TEXT NOT NULL, contract TEXT NOT NULL DEFAULT '',
 namespace TEXT NOT NULL DEFAULT '', namespace_mode TEXT NOT NULL DEFAULT '',
 request BLOB, state BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS dispatch_enqueue_attempts (
 token TEXT PRIMARY KEY, run_id TEXT NOT NULL, request_digest TEXT NOT NULL,
 outcome TEXT NOT NULL CHECK(outcome IN ('pending','unknown','accepted','rejected'))
);
CREATE INDEX IF NOT EXISTS dispatch_enqueue_attempts_run ON dispatch_enqueue_attempts(run_id);
CREATE TABLE IF NOT EXISTS dispatch_admission_session_fences (
 session_hash TEXT PRIMARY KEY, retiring_run TEXT NOT NULL, source TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS dispatch_admission_recoveries (
 event_id TEXT PRIMARY KEY, run_id TEXT NOT NULL, actor TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('inspect','begin','complete')),
 occurred_at TEXT NOT NULL, displayed BLOB NOT NULL, evidence BLOB
);
CREATE INDEX IF NOT EXISTS dispatch_admission_recoveries_run ON dispatch_admission_recoveries(run_id,occurred_at,event_id);

INSERT INTO _dispatch_admission_meta VALUES('schema_version','2'),('submission_schema_version','1'),('authority_id','historical-authority');
