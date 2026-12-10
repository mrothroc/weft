package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

func openFrozenSessionFixture(t *testing.T, fixture string) (string, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	raw, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	return path, root
}

func TestSchemaMigrationV53ToV54RegisteredRepair(t *testing.T) {
	output := captureRepairLogs(t)
	path, root := openFrozenSessionFixture(t, "schema_v53.sql")
	// Snapshot actual predecessor columns, including persisted nonzero generations.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string][][]any{}
	columns := map[string][]string{}
	for _, table := range []string{"task_queue", "gate_checkpoints"} {
		columns[table], err = dbTableColumns(db, table)
		if err != nil {
			t.Fatal(err)
		}
		before[table] = snapshotMigrationTableColumns(t, db, table, columns[table])
	}
	sessionColumns, err := dbTableColumns(db, "work_sessions")
	if err != nil {
		t.Fatal(err)
	}
	preserved := map[string][]any{}
	for _, id := range []string{"active", "duplicate-new", "old-enqueue", "old-redispatch", "manual"} {
		preserved[id] = frozenSessionRow(t, db, sessionColumns, id)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var version string
	if err := s.db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("registered repair did not reach v54: version=%s", version)
	}
	for id, status := range map[string]string{"completed": "ended", "blocked": "ended", "cancelled": "cancelled", "duplicate-old": "abandoned"} {
		var got, reason string
		var ended sql.NullString
		if err := s.db.QueryRow(`SELECT status,ended_at,COALESCE(json_extract(metadata_json,'$.terminal_reason'),'') FROM work_sessions WHERE id=?`, id).Scan(&got, &ended, &reason); err != nil {
			t.Fatal(err)
		}
		wantReason := "task_" + id
		if id == "duplicate-old" {
			wantReason = "superseded"
		}
		if got != status || !ended.Valid || reason != wantReason {
			t.Errorf("registered repair left proven session active: id=%s status=%s reason=%s ended=%v", id, got, reason, ended)
		}
	}
	for id, row := range preserved {
		if got := frozenSessionRow(t, s.db, sessionColumns, id); !reflect.DeepEqual(got, row) {
			t.Errorf("registered repair changed preserved session %s: got=%v want=%v", id, got, row)
		}
	}
	for table, rows := range before {
		if got := snapshotMigrationTableColumns(t, s.db, table, columns[table]); !reflect.DeepEqual(got, rows) {
			t.Errorf("data repair changed generation or queue/checkpoint data: %s", table)
		}
	}
	records := repairLogRecords(t, output)
	if len(records) != 2 {
		t.Fatalf("registered repair summary absent: %s", output.String())
	}
	for _, record := range records {
		switch record["repo_root"] {
		case "/repair":
			if record["level"] != "WARN" || record["active_scanned"] != float64(8) || record["closed_applied"] != float64(4) || record["preserved_total"] != float64(4) {
				t.Fatalf("registered repair counts or WARN differ: %s", output.String())
			}
			if !reflect.DeepEqual(record["preserved_by_reason"], map[string]any{"reservation_or_unlinked": float64(2), "nonterminal_task": float64(1), "live_lease": float64(1)}) || !reflect.DeepEqual(record["closed_by_reason"], map[string]any{"terminal_reference": float64(3), "superseded": float64(1)}) || !reflect.DeepEqual(record["terminal_status_counts"], map[string]any{"ended": float64(2), "cancelled": float64(1), "abandoned": float64(1)}) {
				t.Fatalf("registered repair reason counts differ: %s", output.String())
			}
		case "/expected-preservation":
			if record["level"] != "INFO" || record["active_scanned"] != float64(1) || record["closed_applied"] != float64(0) || record["preserved_total"] != float64(1) {
				t.Fatalf("expected preservation INFO differs: %s", output.String())
			}
		default:
			t.Fatalf("unexpected repair root: %v", record)
		}
		if record["phase"] != "step_applied_commit_pending" {
			t.Fatalf("migration summary falsely claims commit: %v", record)
		}
	}
	t.Logf("registered migration logs:\n%s", output.String())
	snapshot := snapshotMigrationTableColumns(t, s.db, "work_sessions", sessionColumns)
	output.Reset()
	if err := repairApply(t, s); err != nil {
		t.Fatal(err)
	}
	if got := snapshotMigrationTableColumns(t, s.db, "work_sessions", sessionColumns); !reflect.DeepEqual(got, snapshot) {
		t.Fatal("second repair changes persisted rows")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	s, err = New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(repairLogRecords(t, output)) != 0 {
		t.Fatalf("registered repair ran again on reopen: %s", output.String())
	}
}

func frozenSessionRow(t *testing.T, db *sql.DB, columns []string, id string) []any {
	t.Helper()
	// Use the migration snapshot helper so every predecessor column is checked.
	for _, row := range snapshotMigrationTableColumns(t, db, "work_sessions", columns) {
		for i, column := range columns {
			if column == "id" && row[i] == id {
				return row
			}
		}
	}
	t.Fatalf("missing fixture session %s", id)
	return nil
}

func TestSchemaMigrationEarliestFrozenFixtureReachesV54(t *testing.T) {
	path, root := openFrozenSessionFixture(t, "schema_v48.sql")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var version string
	if err := s.db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("earliest frozen fixture did not reach v54: version=%s err=%v", version, err)
	}
	for _, table := range []string{"task_queue", "gate_checkpoints"} {
		columns, err := dbTableColumns(s.db, table)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, column := range columns {
			if column == "lease_generation" {
				found = true
			}
		}
		if !found {
			t.Fatalf("chain lost lease_generation: %s", table)
		}
	}
}

func TestSchemaMigrationV53ToV54AbsentSessions(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "partial.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE _weft_meta(key TEXT PRIMARY KEY,value TEXT NOT NULL); INSERT INTO _weft_meta VALUES('schema_version','53')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := migrateV53ToV54(tx); err != nil {
		t.Fatalf("migration with absent work sessions failed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
