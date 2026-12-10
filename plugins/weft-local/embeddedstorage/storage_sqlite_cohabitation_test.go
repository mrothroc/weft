package embeddedstorage

import (
	"database/sql"
	"strconv"
	"testing"

	"wefthq.dev/weft/internal/capability"
	hostsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	pluginmigrations "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
)

// TestOpenSQLiteStore_RunsPluginCohabitation asserts the production
// OpenSQLiteStore entry point runs the plugin cohabitation migrations
// immediately after the host store opens. The cohabitation contract
// requires every production code path that creates a host-owned SQLite
// store to register the plugin's task-domain ledger entries before any
// task-shaped traffic flows.
func TestOpenSQLiteStore_RunsPluginCohabitation(t *testing.T) {
	t.Parallel()
	tmpDir, dbPath := embeddedStoreProject(t)

	store, err := OpenSQLiteStore(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Production callers don't see the *sql.DB directly; recover it for
	// the assertion via the same accessor the cohabitation runner uses.
	dbAccessor, ok := store.(interface{ DB() *sql.DB })
	if !ok {
		t.Fatalf("store does not expose DB() *sql.DB; production path can't run cohabitation")
	}
	db := dbAccessor.DB()

	applied, err := pluginmigrations.AppliedStepNames(db)
	if err != nil {
		t.Fatalf("AppliedStepNames: %v", err)
	}
	if len(applied) != len(pluginmigrations.Steps) {
		t.Errorf("OpenSQLiteStore did not record all plugin steps; applied=%v want=%d", applied, len(pluginmigrations.Steps))
	}

	// Host's schema_version is at the host's expected baseline AND the
	// plugin runner did not perturb it.
	got := readHostSchemaVersion(t, db)
	if got != hostsqlite.SchemaVersion {
		t.Errorf("host schema_version after OpenSQLiteStore = %d, want %d", got, hostsqlite.SchemaVersion)
	}
}

// TestOpenAndRegisterSQLiteStorage_RunsPluginCohabitation exercises the
// other production entry point that wires the embedded transport.
// Same cohabitation contract: cohabitation runs before any handler dispatch.
func TestOpenAndRegisterSQLiteStorage_RunsPluginCohabitation(t *testing.T) {
	t.Parallel()
	tmpDir, dbPath := embeddedStoreProject(t)
	transport := NewEmbeddedTransport()

	closer, err := OpenAndRegisterSQLiteStorage(transport, dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("OpenAndRegisterSQLiteStorage: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })

	dbAccessor, ok := closer.(interface{ DB() *sql.DB })
	if !ok {
		t.Fatalf("returned closer does not expose DB() *sql.DB")
	}
	db := dbAccessor.DB()

	applied, err := pluginmigrations.AppliedStepNames(db)
	if err != nil {
		t.Fatalf("AppliedStepNames: %v", err)
	}
	if len(applied) != len(pluginmigrations.Steps) {
		t.Errorf("OpenAndRegisterSQLiteStorage did not record plugin steps; applied=%v want=%d", applied, len(pluginmigrations.Steps))
	}
}

// TestLazySQLiteStorage_RunsPluginCohabitationOnOpen verifies the
// cohabitation runner fires when the lazy store finally opens its
// underlying DB. Until the first storage call, no DB exists and no
// ledger row should be present.
func TestLazySQLiteStorage_RunsPluginCohabitationOnOpen(t *testing.T) {
	t.Parallel()
	tmpDir, dbPath := embeddedStoreProject(t)
	capReg := capability.New()
	transport := NewEmbeddedTransport()

	lazy, err := RegisterLazySQLiteStorage(transport, dbPath, tmpDir, false, capReg)
	if err != nil {
		t.Fatalf("RegisterLazySQLiteStorage: %v", err)
	}
	t.Cleanup(func() { _ = lazy.Close() })

	// Force the lazy open via SQLiteDB().
	db, err := lazy.SQLiteDB()
	if err != nil {
		t.Fatalf("SQLiteDB: %v", err)
	}

	applied, err := pluginmigrations.AppliedStepNames(db)
	if err != nil {
		t.Fatalf("AppliedStepNames: %v", err)
	}
	if len(applied) != len(pluginmigrations.Steps) {
		t.Errorf("lazy open did not record plugin steps; applied=%v want=%d", applied, len(pluginmigrations.Steps))
	}
}

// TestOpenSQLiteStore_ReopenPreservesLedger simulates a process
// restart: open, close, reopen — verify the plugin ledger persists and
// the second open does not re-record steps.
func TestOpenSQLiteStore_ReopenPreservesLedger(t *testing.T) {
	t.Parallel()
	tmpDir, dbPath := embeddedStoreProject(t)

	store1, err := OpenSQLiteStore(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("first OpenSQLiteStore: %v", err)
	}
	db1 := store1.(interface{ DB() *sql.DB }).DB()
	first, err := pluginmigrations.AppliedStepNames(db1)
	if err != nil {
		t.Fatalf("first AppliedStepNames: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("close store1: %v", err)
	}

	store2, err := OpenSQLiteStore(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("second OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	db2 := store2.(interface{ DB() *sql.DB }).DB()
	second, err := pluginmigrations.AppliedStepNames(db2)
	if err != nil {
		t.Fatalf("second AppliedStepNames: %v", err)
	}

	if len(first) != len(second) {
		t.Errorf("reopen recorded extra rows: first=%v second=%v", first, second)
	}
}

func readHostSchemaVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	var raw string
	if err := db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&raw); err != nil {
		t.Fatalf("reading host schema_version: %v", err)
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("parsing host schema_version %q: %v", raw, err)
	}
	return n
}
