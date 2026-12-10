package sqlite

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func releasedProcessSchema71(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/process_drain_v69.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = migrateV69ToV70(tx); err != nil {
		t.Fatal(err)
	}
	if err = migrateV70ToV71(tx); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec("UPDATE _weft_meta SET value='71' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestProcessRecoveryUpgradeV71PreservesLiveHolds(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "upgrade.db")
	db := releasedProcessSchema71(t, path)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var version int
	if err = s.DB().QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("recovery upgrade version: %d %v", version, err)
	}
	for _, table := range []string{"worker_process_launches", "worker_process_recovery_operations"} {
		var n int
		if err = s.DB().QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("historical recovery records invented: %s %d %v", table, n, err)
		}
	}
	for table, columns := range map[string][]string{"task_queue": {"process_drain_version", "process_host_json"}, "worker_process_holds": {"recovery_record_json", "recovery_digest", "pending_census_id", "pending_census_principal", "recovered_at"}} {
		for _, column := range columns {
			if _, err = s.DB().Exec("SELECT " + column + " FROM " + table + " LIMIT 0"); err != nil {
				t.Fatal("missing recovery column", table, column, err)
			}
		}
	}
}

func TestProcessHoldReplayAcceptsRestampedV72(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "restamped.db")
	db := releasedProcessSchema71(t, path)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	// Apply the released DDL while retaining the v71 stamp.
	if err := migrateV71ToV72(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var version int
	if err := store.DB().QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("replayed schema version = %d, %v", version, err)
	}
}

func TestProcessRecoveryHistoricalFixtureMatchesReleasedSchema71(t *testing.T) {
	expected := releasedProcessSchema71(t, filepath.Join(t.TempDir(), "released.db"))
	fixture, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fixture.Close() }()
	raw, err := os.ReadFile("testdata/process_recovery_v71.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	catalog := func(db *sql.DB) map[string]string {
		t.Helper()
		rows, err := db.Query("SELECT type,name,sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY type,name")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		out := map[string]string{}
		for rows.Next() {
			var kind, name, ddl string
			if err = rows.Scan(&kind, &name, &ddl); err != nil {
				t.Fatal(err)
			}
			out[kind+":"+name] = normalizedDispatchDDL(ddl)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want, got := catalog(expected), catalog(fixture)
	if len(want) != len(got) {
		t.Fatalf("historical fixture schema object count: %d want %d", len(got), len(want))
	}
	for name, ddl := range want {
		if got[name] != ddl {
			t.Fatalf("historical fixture differs from released schema 71: %s", name)
		}
	}
}
