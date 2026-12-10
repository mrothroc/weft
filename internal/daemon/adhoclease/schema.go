// Package adhoclease owns host-local grants and effect receipts in daemon.db.
// It contains no task policy, workflow interpreter or worker registration.
package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Schema versions are shared by initialization and readiness. Issuer enrollment
// owns the v3 cutover; reopening must preserve it.
const (
	LegacySchemaVersion  = "1"
	CurrentSchemaVersion = "2"
	IssuerSchemaVersion  = "3"
)

// InitializeSchema upgrades the admission marker in the caller's short writer
// transaction. The admission opener owns the marker and authority identity.
func InitializeSchema(ctx context.Context, conn *sql.Conn) error {
	var version string
	if err := conn.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'").Scan(&version); err != nil {
		return err
	}
	if version != LegacySchemaVersion && version != CurrentSchemaVersion && version != IssuerSchemaVersion {
		return fmt.Errorf("unsupported dispatch admission schema marker %q", version)
	}
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}
	// v3 cutover is owned by the drained issuer/witness enrollment transaction.
	// Reopening the admission journal must never downgrade that marker.
	_, err := conn.ExecContext(ctx, "UPDATE _dispatch_admission_meta SET value=? WHERE key='schema_version' AND value<>?", CurrentSchemaVersion, IssuerSchemaVersion)
	return err
}

const schema = `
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
`

// SchemaReady checks only schema structure/version, inside the caller's
// transaction. It confers no lease, session, policy or effect authority.
func SchemaReady(ctx context.Context, conn *sql.Conn) (bool, error) {
	var version string
	if err := conn.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'").Scan(&version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if version != CurrentSchemaVersion && version != IssuerSchemaVersion {
		return false, nil
	}
	return SchemaObjectsReady(ctx, conn, schema)
}

var schemaObjectDeclaration = regexp.MustCompile(`(?m)^CREATE (?:UNIQUE )?(TABLE|INDEX) (?:IF NOT EXISTS )?([a-z_][a-z_0-9]*)[[:space:](]`)

// SchemaObjectsReady derives required names and types from the producers' CREATE
// scripts, rather than maintaining a second manifest. These scripts use simple,
// unquoted table/index declarations. Extra application or issuer objects are OK.
func SchemaObjectsReady(ctx context.Context, conn *sql.Conn, scripts ...string) (ready bool, err error) {
	return schemaObjectsReadyOn(ctx, conn, scripts...)
}

func schemaObjectsReadyOn(ctx context.Context, conn originReader, scripts ...string) (ready bool, err error) {
	required := make(map[string]string)
	for _, script := range scripts {
		declarations := schemaObjectDeclaration.FindAllStringSubmatch(script, -1)
		if len(declarations) == 0 {
			return false, fmt.Errorf("schema script has no recognized object declarations")
		}
		for _, declaration := range declarations {
			required[declaration[2]] = strings.ToLower(declaration[1])
		}
	}
	rows, err := conn.QueryContext(ctx, "SELECT name,type FROM sqlite_schema WHERE type IN ('table','index')")
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return false, err
		}
		if required[name] == kind {
			delete(required, name)
		}
	}
	return len(required) == 0, rows.Err()
}
