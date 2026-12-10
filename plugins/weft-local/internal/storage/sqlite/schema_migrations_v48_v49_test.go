package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestMigrationV48ToV49(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/schema_v48.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO worker_liveness VALUES('/repo','worker','2026-10-01T00:00:00.000000000Z','2026-10-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','retained project','2026-10-01T00:00:00.000000000Z','2026-10-01T00:00:00.000000000Z');
 INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES('task','project','retained task','2026-10-01T00:00:00.000000000Z','2026-10-01T00:00:00.000000000Z');
 INSERT INTO task_queue(id,task_id,task_spec,status,leased_by) VALUES('queue','task','{"prompt":"retained"}','leased','worker')`); err != nil {
		t.Fatal(err)
	}
	before := snapshotMigrationRows(t, db)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	after := snapshotMigrationRows(t, s.DB())
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("migration changed historical rows: before=%v after=%v", before, after)
	}
	var version string
	if err = s.DB().QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	// The chain runs past this hop to the current version, so the value is the
	// live SchemaVersion constant rather than a frozen 49; this test's claim is
	// about the v48->v49 hop's effects, which are version-independent.
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("migrated version = %s, want %d", version, SchemaVersion)
	}
	var count int
	if err = s.DB().QueryRow(`SELECT COUNT(*) FROM pending_escalations`).Scan(&count); err != nil {
		t.Fatalf("outbox missing after migration: %v", err)
	}
	if count != 0 {
		t.Fatalf("migration fabricated %d intents", count)
	}
	fresh := newTestStore(t)
	for _, table := range []string{"pending_escalations", "worker_liveness"} {
		a, err := dbTableColumns(s.DB(), table)
		if err != nil {
			t.Fatal(err)
		}
		b, err := dbTableColumns(fresh.DB(), table)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("fresh/upgraded %s columns differ", table)
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, snapshotMigrationRows(t, s.DB())) {
		t.Fatal("reopen changed historical values")
	}
}

func snapshotMigrationRows(t *testing.T, db *sql.DB) map[string][][]any {
	t.Helper()
	result := map[string][][]any{}
	result["worker_liveness"] = snapshotMigrationTable(t, db, "worker_liveness")
	result["tasks"] = snapshotMigrationTableColumns(t, db, "tasks", []string{
		"id", "project_id", "epic_id", "journey_id", "release_id", "title",
		"description", "acceptance_criteria", "status", "priority", "assigned_to",
		"claimed_by", "claimed_at", "locked_by", "estimated_hours", "created_at", "updated_at", "completed_at",
	})
	// task_queue is snapshotted by its v49 columns: this test predates
	// terminal_at, which the chain adds after this hop, and a
	// SELECT-then-compare must not treat a later hop's additive column as a
	// change to historical values.
	result["task_queue"] = snapshotQueueV49Columns(t, db)
	return result
}

// snapshotQueueV49Columns reads exactly the task_queue columns that existed at
// v49, so the before/after comparison is unaffected by columns added later.
func snapshotQueueV49Columns(t *testing.T, db *sql.DB) [][]any {
	t.Helper()
	return snapshotMigrationTableColumns(t, db, "task_queue", []string{
		"id", "task_id", "task_spec", "status", "priority", "leased_at", "leased_by",
		"lease_expires_at", "project_root", "created_at",
	})
}

func snapshotMigrationTable(t *testing.T, db *sql.DB, table string) [][]any {
	t.Helper()
	return snapshotMigrationTableColumns(t, db, table, nil)
}

func snapshotMigrationTableColumns(t *testing.T, db *sql.DB, table string, columns []string) [][]any {
	t.Helper()
	projection := "*"
	if len(columns) > 0 {
		projection = strings.Join(columns, ", ")
	}
	rows, err := db.Query(`SELECT ` + projection + ` FROM ` + table + ` ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var result [][]any
	for rows.Next() {
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range values {
			dest[i] = &values[i]
		}
		if err = rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}
