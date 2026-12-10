-- Historical host receipt-control DDL captured before the evidence migration.

CREATE TABLE dispatch_preparations (
 preparation_id TEXT PRIMARY KEY, authority_scope TEXT NOT NULL,
 operation_key TEXT NOT NULL, operation_kind TEXT NOT NULL, input_digest TEXT NOT NULL,
 task_id TEXT NOT NULL, repo_root TEXT NOT NULL, begin_request BLOB NOT NULL,
 begin_digest TEXT NOT NULL, namespace TEXT NOT NULL,
 session_ref TEXT NOT NULL DEFAULT '', ownership_token TEXT NOT NULL DEFAULT '',
 phase TEXT NOT NULL CHECK(phase IN ('intent','reserved','release_pending','released','published')),
 bound_run_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 CHECK ((session_ref='' AND ownership_token='') OR (session_ref<>'' AND ownership_token<>'')),
 CHECK (phase NOT IN ('reserved','published') OR session_ref<>''),
 CHECK ((phase='published' AND bound_run_id<>'') OR (phase<>'published' AND bound_run_id=''))
);
CREATE UNIQUE INDEX dispatch_preparations_unpublished ON dispatch_preparations(authority_scope,operation_key)
 WHERE phase IN ('intent','reserved','release_pending');
CREATE INDEX dispatch_preparations_task ON dispatch_preparations(task_id,repo_root,phase);
CREATE TABLE dispatch_provider_handles (
 authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 generation INTEGER NOT NULL CHECK(generation>=0), claim_id TEXT NOT NULL,
 run_id TEXT NOT NULL, token TEXT NOT NULL, namespace TEXT NOT NULL,
 binding_digest TEXT NOT NULL,
 PRIMARY KEY(authority_scope,operation_key)
);

INSERT INTO _dispatch_admission_meta VALUES('provider_schema_version','1');
