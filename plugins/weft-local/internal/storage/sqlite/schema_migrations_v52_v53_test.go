package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

func TestMigrationV52ToV53PreservesEveryColumn(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/schema_v52.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	tables := []string{"task_queue", "gate_checkpoints", "work_sessions"}
	columns := map[string][]string{}
	before := map[string][][]any{}
	for _, table := range tables {
		override := map[string]string{}
		if table == "task_queue" {
			override["status"] = "completed"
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
	// A live row and already-terminal holder history must both survive unchanged.
	if _, err := db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,leased_at,leased_by,lease_expires_at,project_root) VALUES('live','live-task','{}','leased','start','holder','expiry','/root')`); err != nil {
		t.Fatal(err)
	}
	before["task_queue"] = snapshotMigrationTableColumns(t, db, "task_queue", columns["task_queue"])
	if _, err := db.Exec(`CREATE TABLE session_generation_child(id TEXT PRIMARY KEY,session_id TEXT REFERENCES work_sessions(id)); INSERT INTO session_generation_child VALUES('child','id-sentinel')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	assertPreserved := func() {
		t.Helper()
		for _, table := range tables {
			if got := snapshotMigrationTableColumns(t, s.DB(), table, columns[table]); !reflect.DeepEqual(got, before[table]) {
				t.Fatalf("generation migration lost predecessor %s fields: got=%v want=%v", table, got, before[table])
			}
		}
	}
	assertPreserved()
	var zeros int
	if err := s.DB().QueryRow(`SELECT count(*) FROM task_queue WHERE lease_generation=0 AND typeof(lease_generation)='integer'`).Scan(&zeros); err != nil || zeros != 2 {
		t.Fatalf("queue generation backfill missing or fabricated: count=%d err=%v", zeros, err)
	}
	var checkpointGen string
	if err := s.DB().QueryRow(`SELECT lease_generation FROM gate_checkpoints`).Scan(&checkpointGen); err != nil || checkpointGen != "" {
		t.Fatalf("checkpoint generation fabricated: %q %v", checkpointGen, err)
	}
	var version string
	if err := s.DB().QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != strconv.Itoa(SchemaVersion) {
		t.Fatalf("schema version=%q err=%v", version, err)
	}
	fresh := newTestStore(t)
	for _, table := range tables {
		upgraded, err := dbTableColumns(s.DB(), table)
		if err != nil {
			t.Fatal(err)
		}
		freshCols, err := dbTableColumns(fresh.DB(), table)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(upgraded, freshCols) {
			t.Fatalf("fresh/upgraded column order differs for %s: %v / %v", table, upgraded, freshCols)
		}
	}
	checkGenerationConstraints(t, s.DB())
	checkGenerationConstraints(t, fresh.DB())
	var children, fk int
	if err := s.DB().QueryRow(`SELECT count(*) FROM session_generation_child`).Scan(&children); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if children != 1 || fk != 1 {
		t.Fatalf("migration lost FK child/enforcement: %d/%d", children, fk)
	}
	violations, err := s.DB().Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if violations.Next() {
		t.Fatal("generation migration left foreign-key violations")
	}
	if err := violations.Err(); err != nil {
		t.Fatal(err)
	}
	if err := violations.Close(); err != nil {
		t.Fatal(err)
	}
	before["task_queue"] = snapshotMigrationTableColumns(t, s.DB(), "task_queue", columns["task_queue"])
	if _, err := s.DB().Exec(`UPDATE gate_checkpoints SET lease_generation='7'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	assertPreserved()
	if err := s.DB().QueryRow(`SELECT lease_generation FROM gate_checkpoints`).Scan(&checkpointGen); err != nil || checkpointGen != "7" {
		t.Fatalf("reopen reset checkpoint generation: %q %v", checkpointGen, err)
	}
	var generation int64
	if err := s.DB().QueryRow(`SELECT lease_generation FROM task_queue WHERE id='generation-probe'`).Scan(&generation); err != nil || generation != 7 {
		t.Fatalf("reopen reset persisted generation: %d %v", generation, err)
	}
}
func checkGenerationConstraints(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,lease_generation) VALUES('generation-probe','probe','{}',7)`); err != nil {
		t.Fatalf("valid integer generation rejected: %v", err)
	}
	for _, value := range []any{nil, -1, 1.5, "malformed", "9223372036854775808"} {
		if _, err := db.Exec(`UPDATE task_queue SET lease_generation=? WHERE id='generation-probe'`, value); err == nil {
			t.Fatalf("invalid generation accepted: %v", value)
		}
	}
	var gen int64
	if err := db.QueryRow(`SELECT lease_generation FROM task_queue WHERE id='generation-probe'`).Scan(&gen); err != nil || gen != 7 {
		t.Fatalf("invalid write changed generation: %d %v", gen, err)
	}
}

func TestMigrationV52ToV53MissingTablesAndIdempotency(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "partial.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	apply := func() {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := migrateV52ToV53(tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	if _, err := db.Exec(`CREATE TABLE task_queue(id TEXT PRIMARY KEY); INSERT INTO task_queue VALUES('row')`); err != nil {
		t.Fatal(err)
	}
	apply()
	if _, err := db.Exec(`UPDATE task_queue SET lease_generation=42; CREATE TABLE gate_checkpoints(task_id TEXT PRIMARY KEY); INSERT INTO gate_checkpoints VALUES('task')`); err != nil {
		t.Fatal(err)
	}
	apply()
	apply()
	var gen int64
	var checkpoint string
	if err := db.QueryRow(`SELECT lease_generation FROM task_queue`).Scan(&gen); err != nil || gen != 42 {
		t.Fatalf("idempotent migration changed generation: %d %v", gen, err)
	}
	if err := db.QueryRow(`SELECT lease_generation FROM gate_checkpoints`).Scan(&checkpoint); err != nil || checkpoint != "" {
		t.Fatalf("partial checkpoint backfill: %q %v", checkpoint, err)
	}
}
