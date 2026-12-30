package escalation

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func requireLegacyRefusal(t *testing.T, err error, table string) {
	t.Helper()
	var legacy *LegacyEscalationSchemaError
	if !errors.As(err, &legacy) || legacy.Table != table {
		t.Fatalf("expected refusal of %s, got %v", table, err)
	}
	for _, part := range []string{"predates v0.10.0", "back up", "hand-migrate", "docs/maintainer-guide.md#hand-migrating-legacy-escalation-tables"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("missing %q in %v", part, err)
		}
	}
}

func TestLegacySchemaRefusal(t *testing.T) {
	for _, tc := range []struct{ name, ddl, table string }{
		{"history", "CREATE TABLE escalations(id TEXT)", "escalations"},
		{"metadata", "CREATE TABLE _escalation_meta(key TEXT,value TEXT); INSERT INTO _escalation_meta VALUES('schema_version','1')", "_escalation_meta"},
		{"both", string(readFixture(t, "testdata/schema_v0.sql")), "escalations"},
		{"mixed", escalationSchema + "CREATE TABLE Escalations(id TEXT)", "Escalations"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec("PRAGMA journal_mode=DELETE;" + tc.ddl); err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			before := readFixture(t, path)
			for name, open := range map[string]func(string) (*Store, error){
				"create": NewStore, "existing": openExistingStore,
				"inbox": func(path string) (*Store, error) { return OpenInbox(t.Context(), path, false) },
			} {
				t.Run(name, func(t *testing.T) {
					s, err := open(path)
					if s != nil {
						_ = s.Close()
						t.Fatal("returned editable store")
					}
					requireLegacyRefusal(t, err, tc.table)
					if !bytes.Equal(before, readFixture(t, path)) {
						t.Fatal("database changed")
					}
				})
			}
			owner, err := OpenMigrationOwner(path)
			if owner != nil {
				_ = owner.Close()
				t.Fatal("returned administrative handle")
			}
			requireLegacyRefusal(t, err, tc.table)
			if !bytes.Equal(before, readFixture(t, path)) {
				t.Fatal("administrative open changed database")
			}
		})
	}
}

func TestLegacySchemaInLiveWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE escalations(id TEXT)"); err != nil {
		t.Fatal(err)
	}
	before, wal := readFixture(t, path), readFixture(t, path+"-wal")
	s, err := NewStore(path)
	if s != nil {
		_ = s.Close()
		t.Fatal("accepted history in WAL")
	}
	requireLegacyRefusal(t, err, "escalations")
	if !bytes.Equal(before, readFixture(t, path)) || !bytes.Equal(wal, readFixture(t, path+"-wal")) {
		t.Fatal("database or WAL changed")
	}
}

func TestLegacySchemaWriterRecheck(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	if err = checkOwnerOpen(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE _escalation_meta(k TEXT)"); err != nil {
		t.Fatal(err)
	}
	requireLegacyRefusal(t, initializeOwnerSchema(ctx, db), "_escalation_meta")
	requireLegacyRefusal(t, CheckMaintenanceWriter(ctx, db), "_escalation_meta")
}

func TestFreshInboxDoesNotRequireLegacyViews(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name IN ('escalations','_escalation_meta')").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err = s.db.Exec("CREATE VIEW escalations AS SELECT 1; CREATE VIEW _escalation_meta AS SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='view' AND name IN ('escalations','_escalation_meta')").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	owner, err := OpenMigrationOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = owner.Close(); err != nil {
		t.Fatal(err)
	}
}
