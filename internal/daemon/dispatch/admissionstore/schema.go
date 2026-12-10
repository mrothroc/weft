// Package admissionstore persists neutral dispatch identity in daemon.db.
// Submission evidence is independent of execution cursors and acquisition attempts.
package admissionstore

import "wefthq.dev/weft/internal/daemon/adhoclease"

const schemaVersion = adhoclease.CurrentSchemaVersion

const schema = `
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
`
