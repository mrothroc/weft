package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

// TestMigrationV49ToV50 upgrades a frozen v49 database and pins the contract
// the queue read depends on: the additive column is present after the upgrade,
// historical rows survive byte-for-byte, rows that were already terminal read a
// NULL terminal_at (the migration backfills nothing), and the upgraded table
// matches a fresh store's column set.
func TestMigrationV49ToV50(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/schema_v49.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','retained project','2026-10-01T00:00:00.000000000Z','2026-10-01T00:00:00.000000000Z');
 INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES('task','project','retained task','2026-10-01T00:00:00.000000000Z','2026-10-01T00:00:00.000000000Z');
 INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,leased_at) VALUES('queue','task','{"prompt":"retained"}','completed','worker','2026-10-01 00:00:00')`); err != nil {
		t.Fatal(err)
	}
	before := snapshotQueueV49Columns(t, db)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if after := snapshotQueueV49Columns(t, s.DB()); !reflect.DeepEqual(before, after) {
		t.Fatalf("migration changed historical queue rows: before=%v after=%v", before, after)
	}
	var version string
	if err = s.DB().QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("migrated version = %s, want %d", version, SchemaVersion)
	}
	// No backfill: a row that reached a terminal state before the upgrade has
	// no recorded terminal time, and the migration must not invent one.
	var terminalAt sql.NullString
	if err = s.DB().QueryRow(`SELECT terminal_at FROM task_queue WHERE id='queue'`).Scan(&terminalAt); err != nil {
		t.Fatalf("terminal_at missing after migration: %v", err)
	}
	if terminalAt.Valid {
		t.Fatalf("migration fabricated terminal_at = %q for a pre-existing terminal row", terminalAt.String)
	}
	fresh := newTestStore(t)
	a, err := dbTableColumns(s.DB(), "task_queue")
	if err != nil {
		t.Fatal(err)
	}
	b, err := dbTableColumns(fresh.DB(), "task_queue")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("fresh/upgraded task_queue columns differ: upgraded=%v fresh=%v", a, b)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, snapshotQueueV49Columns(t, s.DB())) {
		t.Fatal("reopen changed historical values")
	}
}
