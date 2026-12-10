package migrations_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"testing"

	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	pluginmigrations "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
)

// TestRun_FreshDB exercises the production cohabitation contract: open a
// fresh SQLite DB via the host store, run the plugin migration runner,
// then assert (a) every registered step is recorded in the plugin's
// ledger and (b) the host's _weft_meta.schema_version row is unchanged
// from what the host runner stamped.
func TestRun_FreshDB(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "fresh.db")
	store, err := pluginsqlite.New(dbPath, t.TempDir(), false)
	if err != nil {
		t.Fatalf("pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	db := store.DB()
	hostVersionBefore := mustReadHostSchemaVersion(t, db)

	if err := pluginmigrations.Run(db); err != nil {
		t.Fatalf("plugin migrations Run: %v", err)
	}

	// Every registered step is recorded exactly once.
	applied, err := pluginmigrations.AppliedStepNames(db)
	if err != nil {
		t.Fatalf("AppliedStepNames: %v", err)
	}
	if got, want := len(applied), len(pluginmigrations.Steps); got != want {
		t.Errorf("recorded steps = %d, want %d (applied=%v, registered=%d)", got, want, applied, want)
	}
	for _, step := range pluginmigrations.Steps {
		found := false
		for _, name := range applied {
			if name == step.Name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("registered step %q not recorded in ledger; applied=%v", step.Name, applied)
		}
	}

	// Host's _weft_meta is untouched.
	hostVersionAfter := mustReadHostSchemaVersion(t, db)
	if hostVersionBefore != hostVersionAfter {
		t.Errorf("plugin runner mutated host schema_version: before=%d after=%d (plugin runner MUST NOT touch _weft_meta)", hostVersionBefore, hostVersionAfter)
	}
	if hostVersionAfter != pluginsqlite.SchemaVersion {
		t.Errorf("host schema_version after plugin run = %d, want %d (host's createFreshSchema should have stamped this)", hostVersionAfter, pluginsqlite.SchemaVersion)
	}

	// Plugin ledger table exists and has the expected name.
	if got := pluginmigrations.LedgerTableName(); got == "" {
		t.Errorf("LedgerTableName() returned empty string")
	}
	assertTableExists(t, db, pluginmigrations.LedgerTableName())
}

// TestRun_Idempotent re-invokes Run twice on the same DB and asserts
// that the second pass is a strict no-op (no duplicate ledger rows,
// same recorded set as after the first pass).
func TestRun_Idempotent(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "idempotent.db")
	store, err := pluginsqlite.New(dbPath, t.TempDir(), false)
	if err != nil {
		t.Fatalf("pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	db := store.DB()

	if err := pluginmigrations.Run(db); err != nil {
		t.Fatalf("plugin migrations Run (first): %v", err)
	}
	first, err := pluginmigrations.AppliedStepNames(db)
	if err != nil {
		t.Fatalf("AppliedStepNames after first run: %v", err)
	}

	if err := pluginmigrations.Run(db); err != nil {
		t.Fatalf("plugin migrations Run (second): %v", err)
	}
	second, err := pluginmigrations.AppliedStepNames(db)
	if err != nil {
		t.Fatalf("AppliedStepNames after second run: %v", err)
	}

	if len(first) != len(second) {
		t.Errorf("idempotency violated: first run recorded %d steps, second run recorded %d (first=%v second=%v)", len(first), len(second), first, second)
	}
	for i := range first {
		if first[i] != second[i] {
			t.Errorf("idempotency violated at index %d: first=%q second=%q (full first=%v full second=%v)", i, first[i], second[i], first, second)
		}
	}
}

// TestRun_ReopenAfterClose simulates the production startup sequence:
// open DB, run plugin migrations, close, reopen, run again. Verifies
// the ledger persists across reopens (steps not re-recorded) and the
// host's _weft_meta.schema_version is still untouched by the plugin.
func TestRun_ReopenAfterClose(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "reopen.db")
	projectRoot := t.TempDir()

	// First open + run.
	store1, err := pluginsqlite.New(dbPath, projectRoot, false)
	if err != nil {
		t.Fatalf("first pluginsqlite.New: %v", err)
	}
	if err := pluginmigrations.Run(store1.DB()); err != nil {
		t.Fatalf("first plugin Run: %v", err)
	}
	hostVersion1 := mustReadHostSchemaVersion(t, store1.DB())
	firstApplied, err := pluginmigrations.AppliedStepNames(store1.DB())
	if err != nil {
		t.Fatalf("AppliedStepNames after first run: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("close store1: %v", err)
	}

	// Reopen + run again.
	store2, err := pluginsqlite.New(dbPath, projectRoot, false)
	if err != nil {
		t.Fatalf("second pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	hostVersion2 := mustReadHostSchemaVersion(t, store2.DB())
	if hostVersion1 != hostVersion2 {
		t.Errorf("host schema_version changed across reopen: before=%d after=%d", hostVersion1, hostVersion2)
	}
	if err := pluginmigrations.Run(store2.DB()); err != nil {
		t.Fatalf("second plugin Run: %v", err)
	}
	secondApplied, err := pluginmigrations.AppliedStepNames(store2.DB())
	if err != nil {
		t.Fatalf("AppliedStepNames after second run: %v", err)
	}
	if len(firstApplied) != len(secondApplied) {
		t.Errorf("ledger lost rows across reopen: first=%v second=%v", firstApplied, secondApplied)
	}
	hostVersion3 := mustReadHostSchemaVersion(t, store2.DB())
	if hostVersion2 != hostVersion3 {
		t.Errorf("plugin Run mutated host schema_version after reopen: before=%d after=%d", hostVersion2, hostVersion3)
	}
}

// TestRun_UpgradeFromOlderHostSchema simulates the production upgrade
// path: an existing DB previously stamped at an older host SchemaVersion
// is reopened by the current binary, the host migrator runs migrateSchema
// to the current version, and then the plugin cohabitation runner
// records its ledger entries against the upgraded DB.
//
// The test stamps a real on-disk DB at SchemaVersion-1 (which is a
// supported upgrade source in the host's migrationSteps table), closes
// it, reopens with the current binary so the host's migrator runs, then
// invokes the plugin runner.
//
// Both invariants are asserted:
//   - Host schema_version after reopen = current SchemaVersion (host
//     migrator ran successfully).
//   - Plugin ledger records every registered step exactly once (plugin
//     runner ran successfully on the upgraded DB).
//   - Plugin runner did NOT mutate _weft_meta.schema_version.
func TestRun_UpgradeFromOlderHostSchema(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "upgrade.db")
	projectRoot := t.TempDir()

	// First open creates a fresh DB at the current host SchemaVersion.
	store1, err := pluginsqlite.New(dbPath, projectRoot, false)
	if err != nil {
		t.Fatalf("first pluginsqlite.New: %v", err)
	}
	currentVersion := pluginsqlite.SchemaVersion
	priorVersion := currentVersion - 1
	if _, err := store1.DB().Exec(
		`UPDATE _weft_meta SET value = ? WHERE key = 'schema_version'`,
		strconv.Itoa(priorVersion),
	); err != nil {
		t.Fatalf("stamping schema_version=%d: %v", priorVersion, err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("close store1: %v", err)
	}

	// Reopen — the host migrator should detect the older version and
	// run its in-place migration steps back up to current.
	store2, err := pluginsqlite.New(dbPath, projectRoot, false)
	if err != nil {
		t.Fatalf("second pluginsqlite.New (post-stamp): %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	db := store2.DB()

	hostVersionAfter := mustReadHostSchemaVersion(t, db)
	if hostVersionAfter != currentVersion {
		t.Fatalf("host migrator did not upgrade DB: stamped=%d after-reopen=%d want=%d", priorVersion, hostVersionAfter, currentVersion)
	}

	// Plugin runner against the upgraded DB.
	if err := pluginmigrations.Run(db); err != nil {
		t.Fatalf("plugin Run on upgraded DB: %v", err)
	}
	applied, err := pluginmigrations.AppliedStepNames(db)
	if err != nil {
		t.Fatalf("AppliedStepNames after upgrade: %v", err)
	}
	if len(applied) != len(pluginmigrations.Steps) {
		t.Errorf("plugin steps not all recorded after upgrade: applied=%v want=%d", applied, len(pluginmigrations.Steps))
	}

	// Plugin runner did not mutate host's _weft_meta.schema_version.
	hostVersionFinal := mustReadHostSchemaVersion(t, db)
	if hostVersionFinal != currentVersion {
		t.Errorf("plugin Run mutated host schema_version after upgrade: before=%d after=%d", currentVersion, hostVersionFinal)
	}
}

// TestRun_DetectsMissingLifecycleConstraint deliberately breaks the
// tasks table contract (drops it and recreates without the lifecycle
// CHECK constraints) and asserts the plugin verifier rejects it.
// This is the safety-net test for the canary verifier: if the host
// migrator regressed and left tasks without the lifecycle invariants,
// plugin startup must fail loudly.
func TestRun_DetectsMissingLifecycleConstraint(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "broken.db")
	store, err := pluginsqlite.New(dbPath, t.TempDir(), false)
	if err != nil {
		t.Fatalf("pluginsqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	db := store.DB()

	// Deliberately replace the tasks table with one missing the
	// lifecycle CHECK constraints so the verifier has something to
	// reject. Use a tx to keep the simulated corruption atomic.
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin corruption tx: %v", err)
	}
	// Truncate dependent tables first so FK cascade doesn't error.
	for _, name := range []string{"task_dependencies", "task_progress", "task_status_log", "work_logs", "review_results", "designs", "tasks"} {
		if _, err := tx.Exec("DELETE FROM " + name); err != nil {
			_ = tx.Rollback()
			t.Fatalf("clearing %s: %v", name, err)
		}
	}
	if _, err := tx.Exec("DROP TABLE tasks"); err != nil {
		_ = tx.Rollback()
		t.Fatalf("drop tasks: %v", err)
	}
	if _, err := tx.Exec(`CREATE TABLE tasks (
		id              TEXT PRIMARY KEY,
		project_id      TEXT NOT NULL,
		epic_id         TEXT,
		journey_id      TEXT,
		release_id      TEXT,
		title           TEXT NOT NULL,
		description     TEXT NOT NULL DEFAULT '',
		acceptance_criteria TEXT NOT NULL DEFAULT '',
		status          TEXT NOT NULL DEFAULT 'todo',
		priority        TEXT NOT NULL DEFAULT 'medium',
		assigned_to     TEXT NOT NULL DEFAULT '',
		claimed_by      TEXT NOT NULL DEFAULT '',
		claimed_at      TEXT,
		locked_by       TEXT NOT NULL DEFAULT '',
		estimated_hours REAL NOT NULL DEFAULT 0,
		created_at      TEXT NOT NULL,
		updated_at      TEXT NOT NULL,
		completed_at    TEXT
	)`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("recreate tasks without lifecycle CHECKs: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit corruption tx: %v", err)
	}

	err = pluginmigrations.Run(db)
	if err == nil {
		t.Fatalf("plugin Run accepted a tasks table missing lifecycle CHECKs; expected error")
	}
}

// mustReadHostSchemaVersion reads _weft_meta.schema_version and fails
// the test if it cannot. Returns the parsed int.
func mustReadHostSchemaVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	ctx := context.Background()
	var raw string
	err := db.QueryRowContext(ctx, `SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&raw)
	if err != nil {
		t.Fatalf("reading host schema_version: %v", err)
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("parsing host schema_version %q: %v", raw, err)
	}
	return n
}

// assertTableExists confirms the named table is present in sqlite_master.
func assertTableExists(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	var count int
	err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&count)
	if err != nil {
		t.Fatalf("probing for table %q: %v", name, err)
	}
	if count == 0 {
		t.Errorf("expected table %q to exist; sqlite_master count=0", name)
	}
}
