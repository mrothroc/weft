package sqlite

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
)

// Every weft-local store opener keeps its pragmas on a pooled connection that
// database/sql replaces. Before this, each was applied once with db.Exec, so a
// replacement read busy_timeout=0 and foreign_keys=0 for the rest of the
// process (measured in the worker-hardening capstone).

func TestStoreReplacementConnectionKeepsPragmas(t *testing.T) {
	dir := t.TempDir()
	store, err := New(filepath.Join(dir, "store.db"), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	want := map[string]int{"busy_timeout": 5000, "foreign_keys": 1}
	sqliteguardtest.RequirePragmas(t, store.db, want)
	sqliteguardtest.ReplacePooledConnection(t, store.db)
	sqliteguardtest.RequirePragmas(t, store.db, want)
}

func TestMaintenanceStoreReplacementConnectionKeepsBusyTimeout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	seed, err := New(path, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = seed.Close()
	store, err := New(path, dir, false, WithDecisionMigrationAccess())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sqliteguardtest.ReplacePooledConnection(t, store.db)
	sqliteguardtest.RequirePragmas(t, store.db, map[string]int{"busy_timeout": 5000})
}

func TestReadOnlyStoreReplacementConnectionKeepsPragmas(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	seed, err := New(path, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = seed.Close()
	store, err := NewReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	want := map[string]int{"busy_timeout": 5000, "query_only": 1}
	sqliteguardtest.RequirePragmas(t, store.db, want)
	sqliteguardtest.ReplacePooledConnection(t, store.db)
	sqliteguardtest.RequirePragmas(t, store.db, want)
}

func TestM0ProviderOpenerReplacementConnectionKeepsBusyTimeout(t *testing.T) {
	f := newM0ProviderFixture(t)
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	selected, err := selectM0ProviderPath(f.selected)
	if err != nil {
		t.Fatal(err)
	}
	store, err := openM0ProviderExisting(t.Context(), f.selected, selected)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sqliteguardtest.ReplacePooledConnection(t, store.db)
	sqliteguardtest.RequirePragmas(t, store.db, map[string]int{"busy_timeout": 5000})
}
