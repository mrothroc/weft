package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMigrationV54ToV55PreservesEveryColumn(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/schema_v54.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	tables := []string{"tasks", "task_queue", "gate_checkpoints", "work_sessions"}
	columns := map[string][]string{}
	before := map[string][][]any{}
	for _, table := range tables {
		override := map[string]string{}
		if table == "tasks" {
			override["status"] = "todo"
			override["priority"] = "medium"
		}
		if table == "task_queue" {
			override["status"] = "completed"
			override["lease_generation"] = "7"
		}
		if table == "work_sessions" {
			override["status"] = "revoked"
		}
		seedSentinelRow(t, db, table, tableSentinelSpec{overrides: override})
		cols, err := dbTableColumns(db, table)
		if err != nil {
			t.Fatal(err)
		}
		columns[table] = cols
		before[table] = snapshotMigrationTableColumns(t, db, table, cols)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, table := range tables {
		if got := snapshotMigrationTableColumns(t, s.DB(), table, columns[table]); !reflect.DeepEqual(got, before[table]) {
			t.Fatalf("completion lock migration changed predecessor %s: got=%v want=%v", table, got, before[table])
		}
	}
	fresh := newTestStore(t)
	got, err := dbTableColumns(s.DB(), "task_completion_locks")
	if err != nil {
		t.Fatal(err)
	}
	want, err := dbTableColumns(fresh.DB(), "task_completion_locks")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("fresh/upgrade lock schema mismatch")
	}
	var count int
	if err := s.DB().QueryRow(`SELECT count(*) FROM task_completion_locks`).Scan(&count); err != nil || count != 0 {
		t.Fatal("migration guessed legacy acquisition")
	}
}
