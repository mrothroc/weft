package adhoclease

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// probeBindingDB creates a minimal table mirroring the two binding unique
// indexes, with one seeded row, and returns the open connection.
func probeBindingDB(t *testing.T, seeded string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "probe.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, statement := range []string{
		`CREATE TABLE adhoc_task_bindings(binding_id TEXT PRIMARY KEY, plugin_owner TEXT NOT NULL, plugin_store_id TEXT NOT NULL, task_ref TEXT NOT NULL, lease_token TEXT NOT NULL, phase TEXT NOT NULL)`,
		`CREATE UNIQUE INDEX adhoc_task_bindings_unresolved_task ON adhoc_task_bindings(plugin_owner,plugin_store_id,task_ref) WHERE phase<>'closed'`,
		`CREATE UNIQUE INDEX adhoc_task_bindings_four ON adhoc_task_bindings(plugin_owner,plugin_store_id,task_ref,lease_token)`,
		seeded,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// TestIsUnresolvedTaskBindingConflictProbesThePartialIndex proves the backstop
// classifies only the three-column partial unique index, not the four-column
// UNIQUE that also names lease_token.
func TestIsUnresolvedTaskBindingConflictProbesThePartialIndex(t *testing.T) {
	t.Run("partial three-column index", func(t *testing.T) {
		db := probeBindingDB(t, `INSERT INTO adhoc_task_bindings VALUES('a','o','s','t','lease-1','requested')`)
		_, err := db.Exec(`INSERT INTO adhoc_task_bindings VALUES('b','o','s','t','lease-2','requested')`)
		if !isUnresolvedTaskBindingConflict(err) {
			t.Fatalf("three-column partial unique not classified as retained: %v", err)
		}
	})
	t.Run("four-column unique", func(t *testing.T) {
		db := probeBindingDB(t, `INSERT INTO adhoc_task_bindings VALUES('a','o','s','t','lease-1','closed')`)
		_, err := db.Exec(`INSERT INTO adhoc_task_bindings VALUES('c','o','s','t','lease-1','requested')`)
		if err == nil {
			t.Fatal("four-column unique violation was not detected")
		}
		if isUnresolvedTaskBindingConflict(err) {
			t.Fatalf("four-column unique misclassified as retained: %v", err)
		}
	})
}
