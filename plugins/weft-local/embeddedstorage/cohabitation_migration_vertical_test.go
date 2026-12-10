package embeddedstorage

// Per-vertical migration-runner backstops relocated from the
// internal/app cross-mode-parity suite in the R3 host-test neutralization:
// the behavior under test (OpenSQLiteStore invoking the plugin cohabitation
// migration runner and materialising each vertical's table set + ledger) is
// owned entirely by this package, so the assertions live here. The host app
// boot path keeps its own neutral wiring tests.

import (
	"database/sql"
	"testing"
)

// assertPluginMigrationCreatesTables is the shared per-vertical
// migration-runner assertion. Opens an embedded SQLite store and probes for
// the per-vertical table set, then confirms the plugin migration ledger is
// non-empty.
//
// Parameters:
//   - tables: per-vertical table set that MUST exist after the open.
//   - contractLabel: short human label inserted into the failure
//     message (e.g. "Release migration" / "Design migration") so the
//     regressed contract is clear from a single failing-test line.
func assertPluginMigrationCreatesTables(t *testing.T, tables []string, contractLabel string) {
	t.Helper()
	tmpDir, dbPath := embeddedStoreProject(t)

	store, err := OpenSQLiteStore(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dbAccessor, ok := store.(interface{ DB() *sql.DB })
	if !ok {
		t.Fatalf("store does not expose DB() *sql.DB — cannot verify schema; cohabitation runner contract changed shape")
	}
	db := dbAccessor.DB()

	for _, table := range tables {
		table := table
		t.Run("table="+table, func(t *testing.T) {
			var tableCount int
			err = db.QueryRow(
				`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`,
				table,
			).Scan(&tableCount)
			if err != nil {
				t.Fatalf("probing sqlite_master for %s: %v", table, err)
			}
			if tableCount == 0 {
				t.Errorf("expected table %q does not exist after OpenSQLiteStore — plugin cohabitation runner did not run migrations for %s contract", table, contractLabel)
			}
		})
	}

	// The plugin migration ledger must record at least one step.
	// Single plugin, single ledger — shared across every vertical. An
	// empty ledger means the table got created but no steps ran, which
	// is equally a regression.
	const ledgerTable = "_weft_plugin_weft_local_migrations"
	var stepCount int
	err = db.QueryRow(`SELECT COUNT(*) FROM ` + ledgerTable).Scan(&stepCount)
	if err != nil {
		t.Fatalf("counting rows in %s: %v", ledgerTable, err)
	}
	if stepCount == 0 {
		t.Errorf("plugin migration ledger %s is empty after OpenSQLiteStore — runner ran but recorded no steps; either the Steps slice is empty (regression) or recording is broken", ledgerTable)
	}
}

// TestCrossModeParity_Task_PluginMigrationRunnerInvoked asserts that
// OpenSQLiteStore invokes the plugin cohabitation migration runner and the
// runner records at least one step. This is the runtime backstop for the
// plugin cohabitation contract: if a future refactor accidentally bypasses
// runPluginCohabitationMigrations in OpenSQLiteStore (e.g. by switching to a
// sibling constructor that doesn't call it), this test fails — the ledger
// table won't exist or will be empty.
func TestCrossModeParity_Task_PluginMigrationRunnerInvoked(t *testing.T) {
	t.Parallel()
	tmpDir, dbPath := embeddedStoreProject(t)

	store, err := OpenSQLiteStore(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dbAccessor, ok := store.(interface{ DB() *sql.DB })
	if !ok {
		t.Fatalf("store does not expose DB() *sql.DB — cannot verify ledger; cohabitation runner contract changed shape")
	}
	db := dbAccessor.DB()

	// Ledger table name is _weft_plugin_<plugin>_migrations, constant per
	// plugins/weft-local/internal/storage/sqlite/migrations/runner.go.
	const ledgerTable = "_weft_plugin_weft_local_migrations"

	// 1. Ledger table exists.
	var tableCount int
	err = db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`,
		ledgerTable,
	).Scan(&tableCount)
	if err != nil {
		t.Fatalf("probing sqlite_master for %s: %v", ledgerTable, err)
	}
	if tableCount == 0 {
		t.Fatalf("plugin migration ledger table %q is missing after OpenSQLiteStore — plugin cohabitation runner was not invoked; cohabitation contract regressed", ledgerTable)
	}

	// 2. At least one step has been recorded. Empty ledger means the
	// table got created but no steps ran — equally a regression.
	var stepCount int
	err = db.QueryRow(`SELECT COUNT(*) FROM ` + ledgerTable).Scan(&stepCount)
	if err != nil {
		t.Fatalf("counting rows in %s: %v", ledgerTable, err)
	}
	if stepCount == 0 {
		t.Errorf("plugin migration ledger %s is empty after OpenSQLiteStore — runner ran but recorded no steps; either the Steps slice is empty (regression) or recording is broken", ledgerTable)
	}
}

// TestCrossModeParity_Design_PluginMigrationRunnerHandlesDesignSchema is the
// runtime backstop for the Design-vertical contract that design-domain
// schema is materialised by the plugin migration ledger.
func TestCrossModeParity_Design_PluginMigrationRunnerHandlesDesignSchema(t *testing.T) {
	t.Parallel()
	assertPluginMigrationCreatesTables(t,
		[]string{"designs", "review_results"},
		"Design entity extraction",
	)
}

// TestCrossModeParity_Decision_PluginMigrationRunnerHandlesDecisionSchema
// asserts the Decision schema bootstraps through the cohabitation runner.
// Table names sourced from the plugin's internal sqlite schema (decisions +
// knowledge_relationships — the CREATE TABLE statement uses the longer
// "knowledge_relationships" form; a regression renaming either table would
// silently route reads/writes to a non-existent table).
func TestCrossModeParity_Decision_PluginMigrationRunnerHandlesDecisionSchema(t *testing.T) {
	t.Parallel()
	assertPluginMigrationCreatesTables(t,
		[]string{"decisions", "knowledge_relationships"},
		"Decision schema",
	)
}

// TestCrossModeParity_Journey_PluginMigrationRunnerHandlesJourneySchema
// asserts that opening an embedded SQLite store creates the Journey schema
// through the plugin cohabitation runner.
func TestCrossModeParity_Journey_PluginMigrationRunnerHandlesJourneySchema(t *testing.T) {
	t.Parallel()
	assertPluginMigrationCreatesTables(t,
		[]string{"user_journeys"},
		"Journey migration",
	)
}

// TestCrossModeParity_Project_PluginMigrationRunnerHandlesProjectSchema
// asserts that opening an embedded SQLite store creates the Project schema
// through the plugin cohabitation runner.
func TestCrossModeParity_Project_PluginMigrationRunnerHandlesProjectSchema(t *testing.T) {
	t.Parallel()
	assertPluginMigrationCreatesTables(t,
		[]string{"projects"},
		"Project entity extraction",
	)
}

// TestCrossModeParity_Epic_PluginMigrationRunnerHandlesEpicSchema asserts
// that opening an embedded SQLite store creates the Epic schema through the
// plugin cohabitation runner.
func TestCrossModeParity_Epic_PluginMigrationRunnerHandlesEpicSchema(t *testing.T) {
	t.Parallel()
	assertPluginMigrationCreatesTables(t,
		[]string{"epics"},
		"Epic schema migration",
	)
}

// TestCrossModeParity_Release_PluginMigrationRunnerHandlesReleaseSchema is
// the runtime backstop for the release-vertical contract that release-domain
// schema is materialised by the plugin migration ledger.
func TestCrossModeParity_Release_PluginMigrationRunnerHandlesReleaseSchema(t *testing.T) {
	t.Parallel()
	assertPluginMigrationCreatesTables(t,
		[]string{"releases", "release_dependencies"},
		"Release",
	)
}
