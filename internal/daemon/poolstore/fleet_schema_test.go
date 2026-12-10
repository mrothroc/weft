package poolstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const preFleetWorkersV1 = `CREATE TABLE pool_workers(
 row_key TEXT PRIMARY KEY, project_root TEXT NOT NULL, worker_id TEXT NOT NULL,
 session_instance TEXT, last_seen TEXT NOT NULL, updated_at TEXT NOT NULL,
 UNIQUE(project_root,worker_id,session_instance)
) STRICT;`

func TestOpenRefusesPreFleetV1Catalogs(t *testing.T) {
	for _, tc := range []struct {
		name, change, wantReason string
	}{
		{"pre-change", `DROP TABLE IF EXISTS pool_fleet_enrollments;`, "pool_fleet_enrollment"},
		{"mixed", `
			CREATE TABLE IF NOT EXISTS pool_fleet_enrollments(project_root TEXT, state TEXT);
			CREATE INDEX IF NOT EXISTS pool_fleet_enrollment_state
			 ON pool_fleet_enrollments(project_root,state);`, "pool_workers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := projectRoot(t)
			s, err := Open(t.Context(), root, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			db := openTestDB(t, filepath.Join(root, ".weft", "daemon.db"))
			// The mixed fixture uses the real fresh enrollment table once it
			// exists. Before that, a stand-in supplies the two catalog names.
			if _, err := db.Exec("DROP TABLE pool_workers;" + preFleetWorkersV1 + tc.change); err != nil {
				t.Fatal(err)
			}
			var version string
			if err := db.QueryRow("SELECT value FROM _pool_meta WHERE key='schema_version'").Scan(&version); err != nil || version != "1" {
				t.Fatalf("fixture version = %q, err = %v, want v1", version, err)
			}
			reopened, err := Open(t.Context(), root, nil)
			if reopened != nil {
				_ = reopened.Close()
			}
			refusal, ok := errors.AsType[*SchemaError](err)
			if reopened != nil || !ok || !strings.Contains(refusal.Reason, tc.wantReason) {
				t.Fatalf("Open = %v, want SchemaError naming %s", err, tc.wantReason)
			}
		})
	}
}

func TestFleetSchemaChecks(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, nil)
	const insertEnrollment = `INSERT INTO pool_fleet_enrollments(
		project_root,enrollment_id,worker_id,revision,state,host,port,login,
		host_key_fingerprints,pin_file,pin_digest,identity_file,identity_fingerprint,
		launcher_profile,expected_build,expected_contract,capacity,engines_json,
		native_scope_id,created_at,updated_at,updated_by)
		VALUES(?,?,?,1,?,'worker.example',22,'dev',
		'["SHA256:host"]','/pins','digest','/identity','SHA256:client',
		'pilot','weft-test','1',1,'["test"]',?,'created','updated','operator')`
	const insertWorker = `INSERT INTO pool_workers(
		row_key,project_root,worker_id,last_seen,updated_at,session_instance,
		enrollment_id,enrollment_revision,authority_epoch,native_scope_id,admission)
		VALUES(?,?,?,'seen','updated',?,?,?,?,?,?)`
	scope := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, query string
		args        []any
		wantCheck   bool
	}{
		{"active control", insertEnrollment, []any{root, "e1", "w1", "active", scope}, false},
		{"rotating without candidate", insertEnrollment, []any{root, "e2", "w2", "rotating", scope}, true},
		{"revoked without timestamp", insertEnrollment, []any{root, "e3", "w3", "revoked", scope}, true},
		{"legacy worker control", insertWorker, []any{"r1", root, "w1", nil, nil, nil, nil, nil, nil}, false},
		{"fleet worker control", insertWorker, []any{"r2", root, "w1", "s1", "e1", 1, 1, scope, "open"}, false},
		{"partial fleet columns", insertWorker, []any{"r3", root, "w1", "s2", "e1", nil, 1, scope, "open"}, true},
		{"fleet columns without session", insertWorker, []any{"r4", root, "w1", nil, "e1", 1, 1, scope, "open"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.immediate(t.Context(), func(ctx context.Context, conn *sql.Conn) error {
				_, err := conn.ExecContext(ctx, tc.query, tc.args...)
				return err
			})
			if !tc.wantCheck {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if sqliteErr, ok := errors.AsType[*sqlite.Error](err); !ok || sqliteErr.Code() != sqlite3.SQLITE_CONSTRAINT_CHECK {
				t.Fatalf("insert = %v, want SQLITE_CONSTRAINT_CHECK", err)
			}
		})
	}
}
