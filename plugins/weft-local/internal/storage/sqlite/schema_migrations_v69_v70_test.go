package sqlite

import (
	"crypto/sha256"

	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func processDrainV69DB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "v69.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	raw, err := os.ReadFile("testdata/process_drain_v69.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != "69" {
		t.Fatalf("not genuine v69: %s/%v", version, err)
	}
	return path, db
}

func processDrainSnapshot(t *testing.T, db *sql.DB, table string, columns []string) [][]any {
	t.Helper()
	quoted := make([]string, len(columns))
	for i, c := range columns {
		quoted[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
	}
	rows, err := db.Query("SELECT " + strings.Join(quoted, ",") + " FROM " + table + " ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var result [][]any
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func processDrainColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var columns []string
	for rows.Next() {
		var cid, required, pk int
		var name, kind string
		var d any
		if err := rows.Scan(&cid, &name, &kind, &required, &d, &pk); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

func TestV69ToV70ProcessDrainMigration(t *testing.T) {
	path, db := processDrainV69DB(t)
	const stamp = "2026-10-31T12:00:00.000000000Z"
	for _, statement := range []string{
		"INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','project','" + stamp + "','" + stamp + "')",
		"INSERT INTO tasks(id,project_id,title,status,claimed_by,claimed_at,created_at,updated_at) VALUES('task','project','task','claimed','worker','" + stamp + "','" + stamp + "','" + stamp + "')",
		"INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,placement,project_root,lease_expires_at) VALUES('queue','task','{}','leased','worker',7,'run',2,'pool','/project','2099-01-01T00:00:00.000000000Z')",
		"INSERT INTO task_queue(id,task_id,task_spec,status) VALUES('closed','history','{}','completed')",
		"INSERT INTO work_sessions(id,agent_id,task_id,repo_root,metadata_json,started_at,created_at,updated_at) VALUES('session','agent','task','/project','{\"lease_worker_id\":\"worker\",\"lease_queue_row_id\":\"queue\",\"lease_generation\":\"7\",\"run_id\":\"run\",\"run_attempt\":\"2\",\"lease_execution_id\":\"execution\",\"lease_root\":\"/project\"}','" + stamp + "','" + stamp + "','" + stamp + "')",
		"INSERT INTO task_completion_locks(task_id,locker_id,queue_id,lease_generation,lease_root) VALUES('task','claim-owner','queue',7,'/project')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	tables := []string{"tasks", "task_queue", "work_sessions", "task_completion_locks"}
	cols := map[string][]string{}
	before := map[string][][]any{}
	for _, table := range tables {
		cols[table] = processDrainColumns(t, db, table)
		before[table] = processDrainSnapshot(t, db, table, cols[table])
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var version int
	if err := s.DB().QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != RegisteredSchemaVersion() {
		t.Fatalf("upgrade: %d/%v", version, err)
	}
	for _, table := range tables {
		if got := processDrainSnapshot(t, s.DB(), table, cols[table]); !reflect.DeepEqual(got, before[table]) {
			t.Fatalf("migration changed existing %s data", table)
		}
	}
	var required int
	if err := s.DB().QueryRow("SELECT process_drain_hold_required FROM task_queue WHERE id='queue'").Scan(&required); err != nil || required != 0 {
		t.Fatalf("pre-v70 grant incorrectly enrolled: %d/%v", required, err)
	}
	if err := s.DB().QueryRow("SELECT process_drain_hold_required FROM task_queue WHERE id='closed'").Scan(&required); err != nil || required != 0 {
		t.Fatalf("historical settlement reclassified: %d/%v", required, err)
	}
	var holds int
	if err := s.DB().QueryRow("SELECT count(*) FROM worker_process_holds").Scan(&holds); err != nil || holds != 0 {
		t.Fatalf("live grant counted twice: %d/%v", holds, err)
	}
	if _, err := s.DB().Exec("UPDATE task_queue SET process_drain_hold_required=2"); err == nil {
		t.Fatal("invalid grant policy accepted")
	}
	for _, column := range []string{"hold_revision", "retirement_generation", "material_root", "material_state", "retained_checkpoint_json", "retained_checkpoint_digest", "release_operation_id", "release_intent_digest", "release_audit_id", "release_actor", "release_actor_source", "release_reason", "released_at", "release_snapshot_json", "release_snapshot_digest", "release_queue_effect", "release_receipt_json"} {
		if !slices.Contains(processDrainColumns(t, s.DB(), "worker_process_holds"), column) {
			t.Errorf("missing future owner column %s", column)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(path, "/project", false)
	if err != nil {
		t.Fatal("reopen", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestProcessDrainMigrationPreservesPreV70OrphanLock(t *testing.T) {
	path, db := processDrainV69DB(t)
	if _, err := db.Exec("PRAGMA foreign_keys=OFF; INSERT INTO task_completion_locks(task_id,locker_id,queue_id,lease_generation,lease_root) VALUES('missing','owner','missing-queue',7,'/project')"); err != nil {
		t.Fatal(err)
	}
	columns := processDrainColumns(t, db, "task_completion_locks")
	before := processDrainSnapshot(t, db, "task_completion_locks", columns)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, "/project", false)
	if err != nil {
		t.Fatal("legacy store failed to open", err)
	}
	defer func() { _ = s.Close() }()
	if got := processDrainSnapshot(t, s.DB(), "task_completion_locks", columns); !reflect.DeepEqual(got, before) {
		t.Fatal("pre-v70 lock was altered or released")
	}
	var holds, grants int
	if err := s.DB().QueryRow("SELECT count(*) FROM worker_process_holds").Scan(&holds); err != nil || holds != 0 {
		t.Fatal("pre-v70 orphan acquired a fabricated hold", err)
	}
	if err := s.DB().QueryRow("SELECT count(*) FROM task_queue").Scan(&grants); err != nil || grants != 0 {
		t.Fatal("migration fabricated an acquisition", err)
	}
}

func TestReleasedMigrationsThroughV69Unchanged(t *testing.T) {
	var manifest struct {
		RegistrySHA256 string            `json:"registry_sha256"`
		SourceRevision string            `json:"source_revision"`
		Files          map[string]string `json:"files"`
	}
	raw, err := os.ReadFile("testdata/released_migrations_v69.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.SourceRevision != "886fc6d34" || len(manifest.Files) == 0 {
		t.Fatal("missing historical provenance")
	}
	registry, err := os.ReadFile("schema_migrations.go")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(releasedMigrationRegistrySource(t, string(registry)))
	if hex.EncodeToString(sum[:]) != manifest.RegistrySHA256 {
		t.Fatal("released migration runner or registry prefix changed")
	}

	for path, want := range manifest.Files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if path == "schema_migrations_v67_v68.go" {
			raw = releasedSchedulerMigrationSource(t, string(raw))
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != want {
			t.Errorf("released migration changed: %s", path)
		}
	}
}

func TestProcessDrainMigrationRejectsBadPolicyBeforeVersionCommit(t *testing.T) {
	path, db := processDrainV69DB(t)
	if _, err := db.Exec("ALTER TABLE task_queue ADD COLUMN process_drain_hold_required TEXT"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := New(path, "/project", false); err == nil {
		_ = s.Close()
		t.Fatal("incompatible policy shape accepted")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var version string
	if err := db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != "69" {
		t.Fatal("invalid migration stamped latest version", err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='worker_process_holds'").Scan(&count); err != nil || count != 0 {
		t.Fatal("incompatible shape committed partial holds", err)
	}
}

func TestProcessDrainCurrentVersionVerifierDoesNotRepairMissingHoldSchema(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "current.db")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec("DROP TABLE worker_process_holds"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := New(path, root, false); err == nil {
		_ = s.Close()
		t.Fatal("missing current-version hold schema silently repaired")
	}
}
