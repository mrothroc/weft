package runstate

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestRangeHandoffMigrationPreservesState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	// Historical schema is literal: the migration must preserve existing records.
	_, err = db.Exec(`CREATE TABLE _run_state_meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
 INSERT INTO _run_state_meta VALUES('schema_version','1'),('store_id','retained-store');
 CREATE TABLE run_states(run_id TEXT PRIMARY KEY,schema_version INTEGER NOT NULL,revision INTEGER NOT NULL,scope_id TEXT NOT NULL,subject_owner TEXT NOT NULL,subject_store TEXT NOT NULL,task_ref TEXT,author_ref TEXT NOT NULL,workflow_name TEXT NOT NULL,workflow_version TEXT NOT NULL,workflow_sha256 TEXT NOT NULL,state_json BLOB NOT NULL,updated_at TEXT NOT NULL);
 INSERT INTO run_states VALUES('retained',1,1,'scope','owner','store','item','author','opaque','1','digest','{}','stamp');`)
	if err != nil {
		t.Fatal(err)
	}
	s := New(path)
	if err = s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	var version, id string
	if err = db.QueryRow(`SELECT value FROM _run_state_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "2" {
		t.Fatalf("range handoff schema=%s; want 2", version)
	}
	if err = db.QueryRow(`SELECT value FROM _run_state_meta WHERE key='store_id'`).Scan(&id); err != nil || id != "retained-store" {
		t.Fatal(id, err)
	}
	var raw []byte
	if err = db.QueryRow(`SELECT handoff_json FROM run_states WHERE run_id='retained'`).Scan(&raw); err != nil || raw != nil {
		t.Fatalf("legacy handoff=%q err=%v", raw, err)
	}
	if err = s.Initialize(t.Context()); err != nil {
		t.Fatal("migration replay", err)
	}
}
