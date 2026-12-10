package sqliteguard_test

import (
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
)

// The caller's pragma set runs on every connection the pool opens, so a
// replacement connection is configured exactly like the first.
func TestOpenAppliesPragmasToEveryConnection(t *testing.T) {
	db, _, err := sqliteguard.Open(filepath.Join(t.TempDir(), "g.db"), "control",
		[]string{"PRAGMA busy_timeout=1234", "PRAGMA foreign_keys=ON"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	want := map[string]int{"busy_timeout": 1234, "foreign_keys": 1}
	sqliteguardtest.RequirePragmas(t, db, want)
	for range 3 {
		sqliteguardtest.ReplacePooledConnection(t, db)
		sqliteguardtest.RequirePragmas(t, db, want)
	}
}

// With no pragma set the connection keeps the driver defaults.
func TestOpenWithoutPragmasKeepsDriverDefaults(t *testing.T) {
	db, _, err := sqliteguard.Open(filepath.Join(t.TempDir(), "g.db"), "control", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sqliteguardtest.RequirePragmas(t, db, map[string]int{"busy_timeout": 0, "foreign_keys": 0})
}

// A pragma that fails refuses the connection: no half-configured connection
// reaches the pool, and the error names the pragma.
func TestOpenRefusesConnectionWhenPragmaFails(t *testing.T) {
	db, _, err := sqliteguard.Open(filepath.Join(t.TempDir(), "g.db"), "control",
		[]string{"PRAGMA busy_timeout=5000", "PRAGMA definitely not sql"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	err = db.Ping()
	if err == nil || !strings.Contains(err.Error(), "PRAGMA definitely not sql") {
		t.Fatalf("a failing pragma must refuse the connection and name the pragma, got %v", err)
	}
	if got := db.Stats().OpenConnections; got != 0 {
		t.Fatalf("a refused connection must not stay open, %d open", got)
	}
}
