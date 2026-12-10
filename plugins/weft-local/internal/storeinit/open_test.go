package storeinit

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	migrations "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
)

func closeStore(t *testing.T, s storage.Store) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Errorf("close store: %v", err)
	}
}

func assertLedger(t *testing.T, db *sql.DB) {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='_weft_plugin_weft_local_migrations'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("plugin migration ledger is missing after read-write open")
	}
	names, err := migrations.AppliedStepNames(db)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, name := range names {
		seen[name] = true
	}
	if len(names) != len(migrations.Steps) {
		t.Fatalf("ledger = %v, want every migration step", names)
	}
	for _, step := range migrations.Steps {
		if !seen[step.Name] {
			t.Fatalf("ledger missing migration %s", step.Name)
		}
	}
	var version int
	if err := db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != sqlite.SchemaVersion {
		t.Fatalf("schema version %d: %v", version, err)
	}
}

func TestOpenSQLite_RunsCohabitationOnEveryOpen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "missing", "sdlc.db")
	s, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	assertLedger(t, s.(interface{ DB() *sql.DB }).DB())
	closeStore(t, s)
	fixture, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.DB().Exec(`DELETE FROM _weft_plugin_weft_local_migrations WHERE name=?`, migrations.Steps[0].Name); err != nil {
		t.Fatal(err)
	}
	closeStore(t, fixture)
	reopened, err := OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, reopened)
	assertLedger(t, reopened.(interface{ DB() *sql.DB }).DB())
}

func TestOpenSQLite_MigrationFailure(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	fixture, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.DB().Exec(`CREATE TABLE _weft_plugin_weft_local_migrations (broken TEXT)`); err != nil {
		t.Fatal(err)
	}
	closeStore(t, fixture)
	s, err := OpenSQLite(path, root, false)
	if s != nil || err == nil || !strings.Contains(err.Error(), "plugin cohabitation migrations:") || errors.Unwrap(err) == nil {
		t.Fatalf("migration failure store=%v error=%v", s, err)
	}
	fixture, err = sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.DB().Exec(`DROP TABLE _weft_plugin_weft_local_migrations`); err != nil {
		t.Fatal(err)
	}
	closeStore(t, fixture)
	s, err = OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, s)
	assertLedger(t, s.(interface{ DB() *sql.DB }).DB())
}

func TestOpenSQLite_OpenFailureReturnsNilStore(t *testing.T) {
	root := t.TempDir()
	s, err := OpenSQLite(root, root, false)
	if s != nil || err == nil {
		t.Fatalf("opening a directory returned %v, %v", s, err)
	}
}
