package poolstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type SchemaError struct{ Reason string }

func (e *SchemaError) Error() string { return "pool schema: " + e.Reason }

const schemaVersion = "1"

const poolWorkersDDL = `CREATE TABLE pool_workers(
 row_key TEXT PRIMARY KEY, project_root TEXT NOT NULL, worker_id TEXT NOT NULL,
 session_instance TEXT, last_seen TEXT NOT NULL, updated_at TEXT NOT NULL,
 enrollment_id TEXT, enrollment_revision INTEGER, authority_epoch INTEGER, native_scope_id TEXT,
 admission TEXT CHECK(admission IN ('open','draining','fenced')),
 UNIQUE(project_root,worker_id,session_instance),
 CHECK((enrollment_id IS NULL)=(enrollment_revision IS NULL)
   AND (enrollment_id IS NULL)=(authority_epoch IS NULL)
   AND (enrollment_id IS NULL)=(native_scope_id IS NULL)
   AND (enrollment_id IS NULL)=(admission IS NULL)),
 CHECK(enrollment_id IS NULL OR session_instance IS NOT NULL)
) STRICT`

const schema = `CREATE TABLE _pool_meta(key TEXT PRIMARY KEY,value TEXT NOT NULL) STRICT;
CREATE TABLE pool_runs(
 row_key TEXT PRIMARY KEY, legacy_key TEXT UNIQUE, run_id TEXT UNIQUE,
 admission_key TEXT UNIQUE, admission_digest TEXT, dispatched_at TEXT, placement TEXT,
 target TEXT, predecessor_run_id TEXT, task_ref TEXT, request BLOB NOT NULL,
 priority INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL, terminal_at TEXT,
 status TEXT NOT NULL CHECK(status IN
 ('provisional','pending','leased','completed','failed','cancelled','archived_identity_required')),
 CHECK((status IN ('completed','failed','cancelled','archived_identity_required')) =
       (terminal_at IS NOT NULL)),
 CHECK((status='archived_identity_required' AND legacy_key IS NOT NULL
        AND run_id IS NULL AND dispatched_at IS NULL AND placement IS NULL)
    OR (status<>'archived_identity_required' AND run_id IS NOT NULL
        AND length(run_id)>0 AND dispatched_at IS NOT NULL AND placement IS 'pool'
        AND admission_key IS NOT NULL AND admission_digest IS NOT NULL AND target IS NOT NULL))
) STRICT;
CREATE INDEX pool_queue ON pool_runs(status,target,priority DESC,created_at,row_key);
CREATE TABLE pool_grants(
 run_id TEXT NOT NULL REFERENCES pool_runs(run_id),
 attempt INTEGER NOT NULL CHECK(attempt>0), generation INTEGER NOT NULL CHECK(generation>0),
 lease_token TEXT NOT NULL, worker_id TEXT NOT NULL, session_instance TEXT NOT NULL,
 leased_at TEXT NOT NULL, expires_at TEXT NOT NULL, retired_at TEXT,
 PRIMARY KEY(run_id,generation), UNIQUE(run_id,attempt)
) STRICT;
CREATE UNIQUE INDEX pool_current_grant ON pool_grants(run_id) WHERE retired_at IS NULL;
CREATE INDEX pool_grant_expiry ON pool_grants(expires_at) WHERE retired_at IS NULL;
CREATE TABLE pool_operations(
 run_row TEXT NOT NULL REFERENCES pool_runs(row_key), kind TEXT NOT NULL, op_key TEXT NOT NULL,
 generation INTEGER, request_digest TEXT NOT NULL, envelope_version INTEGER NOT NULL,
 intent BLOB, receipt BLOB, created_at TEXT NOT NULL, settled_at TEXT,
 PRIMARY KEY(run_row,kind,op_key), CHECK((receipt IS NULL)=(settled_at IS NULL))
) STRICT;
` + poolWorkersDDL + `;
CREATE TABLE pool_fleet_enrollments(
 project_root TEXT NOT NULL, enrollment_id TEXT NOT NULL, worker_id TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>0),
 state TEXT NOT NULL CHECK(state IN ('active','rotating','revoked')),
 host TEXT NOT NULL, port INTEGER NOT NULL CHECK(port BETWEEN 1 AND 65535), login TEXT NOT NULL,
 host_key_fingerprints TEXT NOT NULL, pin_file TEXT NOT NULL, pin_digest TEXT NOT NULL,
 identity_file TEXT NOT NULL, identity_fingerprint TEXT NOT NULL,
 candidate_identity_file TEXT, candidate_identity_fingerprint TEXT, candidate_staged_at TEXT,
 launcher_profile TEXT NOT NULL, expected_build TEXT NOT NULL, expected_contract TEXT NOT NULL,
 capacity INTEGER NOT NULL CHECK(capacity>0), engines_json TEXT NOT NULL,
 native_scope_id TEXT NOT NULL CHECK(length(native_scope_id)=64),
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL, revoked_at TEXT, updated_by TEXT NOT NULL,
 PRIMARY KEY(project_root,enrollment_id), UNIQUE(project_root,worker_id),
 CHECK((state='rotating')=(candidate_identity_file IS NOT NULL)),
 CHECK((candidate_identity_file IS NULL)=(candidate_identity_fingerprint IS NULL)),
 CHECK((candidate_identity_file IS NULL)=(candidate_staged_at IS NULL)),
 CHECK((state='revoked')=(revoked_at IS NOT NULL))
) STRICT;
CREATE INDEX pool_fleet_enrollment_state ON pool_fleet_enrollments(project_root,state);
CREATE TABLE pool_process_holds(
 hold_id TEXT PRIMARY KEY, run_row TEXT NOT NULL REFERENCES pool_runs(row_key),
 generation INTEGER NOT NULL, retirement_generation INTEGER NOT NULL, hold_revision INTEGER NOT NULL,
 worker_id TEXT NOT NULL, host_namespace TEXT NOT NULL, material_root TEXT NOT NULL,
 capacity_state TEXT NOT NULL, material_state TEXT NOT NULL, held_at TEXT NOT NULL,
 observed_at TEXT, binding_json BLOB NOT NULL, process_drain_json TEXT NOT NULL,
 UNIQUE(run_row,generation)
) STRICT;
CREATE TABLE pool_process_launches(
 run_row TEXT NOT NULL REFERENCES pool_runs(row_key), generation INTEGER NOT NULL,
 nonce TEXT NOT NULL, phase TEXT NOT NULL, binding_json BLOB NOT NULL,
 host_json TEXT NOT NULL, record_json TEXT NOT NULL, payload_digest TEXT NOT NULL,
 recorded_at TEXT NOT NULL, PRIMARY KEY(run_row,generation,nonce,phase)
) STRICT;
CREATE TABLE pool_process_recovery_operations(
 operation_id TEXT PRIMARY KEY, hold_id TEXT NOT NULL REFERENCES pool_process_holds(hold_id),
 action TEXT NOT NULL, principal TEXT NOT NULL, intent_digest TEXT NOT NULL,
 generation_fence INTEGER NOT NULL, receipt_json TEXT NOT NULL, recorded_at TEXT NOT NULL
) STRICT;
CREATE TABLE pool_external_effect_pre_entry_decisions(
 run_id TEXT NOT NULL, lease_token TEXT NOT NULL, generation INTEGER NOT NULL,
 project_root TEXT NOT NULL, worktree_path TEXT NOT NULL, grant_json TEXT NOT NULL,
 PRIMARY KEY(run_id,lease_token,generation)
) STRICT;
`

var catalog = map[string]string{
	"_pool_meta":                               "table",
	"pool_runs":                                "table",
	"pool_grants":                              "table",
	"pool_operations":                          "table",
	"pool_workers":                             "table",
	"pool_fleet_enrollments":                   "table",
	"pool_process_holds":                       "table",
	"pool_process_launches":                    "table",
	"pool_process_recovery_operations":         "table",
	"pool_external_effect_pre_entry_decisions": "table",
	"pool_queue":                               "index",
	"pool_current_grant":                       "index",
	"pool_grant_expiry":                        "index",
	"pool_fleet_enrollment_state":              "index",
}

func initialize(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `SELECT name,type FROM sqlite_schema
		WHERE name='_pool_meta' OR name GLOB 'pool_*'`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	found := make(map[string]string)
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return err
		}
		found[name] = kind
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(found) == 0 {
		if _, err := conn.ExecContext(ctx, schema); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO _pool_meta(key,value) VALUES
			('schema_version',?),('authority_id',?),('authority_epoch','1'),('cutover_epoch','0')`,
			schemaVersion, rand.Text())
		return err
	}

	if found["_pool_meta"] != "table" {
		return &SchemaError{Reason: "missing metadata table in existing pool catalog"}
	}
	version, err := metadata(ctx, conn, "schema_version")
	if err != nil {
		return err
	}
	if version != schemaVersion {
		return &SchemaError{Reason: fmt.Sprintf("unsupported version %q", version)}
	}
	for name, kind := range catalog {
		if found[name] != kind {
			return &SchemaError{Reason: fmt.Sprintf("missing %s %s in existing pool catalog", kind, name)}
		}
	}
	if len(found) != len(catalog) {
		return &SchemaError{Reason: "unexpected objects in pool catalog"}
	}
	if err := validatePoolWorkers(ctx, conn); err != nil {
		return err
	}
	if _, err := metadata(ctx, conn, "authority_id"); err != nil {
		return err
	}
	for _, key := range []string{"authority_epoch", "cutover_epoch"} {
		value, err := metadata(ctx, conn, key)
		if err != nil {
			return err
		}
		if _, err := strconv.ParseUint(value, 10, 64); err != nil {
			return &SchemaError{Reason: "invalid " + key}
		}
	}
	return nil
}

func validatePoolWorkers(ctx context.Context, conn *sql.Conn) error {
	var definition string
	if err := conn.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name='pool_workers'").Scan(&definition); err != nil {
		return err
	}
	if strings.Join(strings.Fields(definition), " ") != strings.Join(strings.Fields(poolWorkersDDL), " ") {
		return &SchemaError{Reason: "incompatible pool_workers definition in existing pool catalog"}
	}
	return nil
}

func metadata(ctx context.Context, conn *sql.Conn, key string) (string, error) {
	var value string
	err := conn.QueryRowContext(ctx, `SELECT value FROM _pool_meta WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) || err == nil && value == "" {
		return "", &SchemaError{Reason: "missing " + key}
	}
	return value, err
}
