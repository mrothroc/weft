package admissionstore

import (
	"context"
	"database/sql"
	"errors"
)

// Receipt control has an independent marker: legacy submission evidence is never
// upgraded into provider evidence by the additive migration.
const providerSchemaVersion = "2"

const providerEvidenceSchema = `
CREATE TABLE dispatch_provider_evidence (
 run_id TEXT NOT NULL, effect_id TEXT NOT NULL, kind TEXT NOT NULL,
 command_digest TEXT NOT NULL, evidence BLOB NOT NULL,
 host_generation TEXT NOT NULL, host_claim_id TEXT NOT NULL,
 PRIMARY KEY(run_id,effect_id)
);
`

const providerSchema = `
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
`

func initializeProvider(ctx context.Context, c *sql.Conn) error {
	var version string
	err := c.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='provider_schema_version'").Scan(&version)
	if err == nil {
		if version == "1" {
			if _, err = c.ExecContext(ctx, providerEvidenceSchema); err != nil {
				return err
			}
			_, err = c.ExecContext(ctx, "UPDATE _dispatch_admission_meta SET value=? WHERE key='provider_schema_version'", providerSchemaVersion)
			return err
		}
		if version != providerSchemaVersion {
			return ErrConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err = c.ExecContext(ctx, providerSchema); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, providerEvidenceSchema); err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, "INSERT INTO _dispatch_admission_meta VALUES('provider_schema_version',?)", providerSchemaVersion)
	return err
}
