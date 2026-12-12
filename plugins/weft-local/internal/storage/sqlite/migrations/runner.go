// Package migrations holds the Go-coded cohabitation runner that the
// weft-local plugin invokes against the shared SQLite database opened by
// the host's internal/storage/sqlite package.
//
// An earlier extraction phase introduced this package as the first half of the Task
// vertical's storage extraction:
//
//   - The canonical DDL is Go: the migrator in the parent sqlite package
//     applies it idempotently via schema constants + the migrateVxxToVyy
//     step list. This directory once also held documentary .sql copies of
//     some of that DDL; nothing read or executed them and they had to be
//     kept in sync by hand, so they were retired.
//
//   - The plugin-owned cohabitation runner exposed here records that
//     weft-local owns the task-vertical schema on the shared SQLite DB
//     opened by the host, and verifies the task-domain invariants
//     (lifecycle CHECK constraints, indexes) the host's generic
//     migrator must have already established for tasks/task_progress/
//     task_status_log/task_dependencies/work_logs.
//
//     The plugin runner NEVER updates the host's _weft_meta.schema_version
//     row — host and plugin track schema state independently:
//
//   - Host: _weft_meta(schema_version) drives the host's
//     createFreshSchema / migrateSchema state machine.
//
//   - Plugin: _weft_plugin_weft_local_migrations(name, applied_at)
//     records which plugin-owned cohabitation steps have run so the
//     runner is idempotent across reopens.
//
// The host task-domain storage code has been deleted; the plugin schema.go
// (in the parent package) is now the sole authority for task DDL on
// fresh-init DBs. This package was strictly additive — no host code was
// removed and no schema column was changed during its introduction.
package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

// PluginName is the canonical weft-local plugin identifier. It is folded
// into the ledger table name so any future cohabiting plugin (e.g. an
// experiment vertical) has a non-colliding tracking namespace.
const PluginName = "weft_local"

// ledgerTable is the per-plugin migration tracking table. It is created
// on first invocation of [Run] and is the single source of truth for
// which plugin-owned cohabitation steps have run against this DB.
//
// Why a per-plugin ledger (not host's _weft_meta): host and plugin track
// schema state independently per the plugin-extraction design. Reusing
// _weft_meta.schema_version would create a circular dependency where the
// plugin's ledger and the host's version compete for the same counter,
// breaking reopens after either side bumps its own version.
const ledgerTable = "_weft_plugin_" + PluginName + "_migrations"

// CohabitationStep is one ledger entry — a name that identifies the
// step plus an idempotent function that asserts (and in narrow cases
// repairs) the task-domain invariant the step owns. Steps are recorded
// in the ledger only after their Verify function returns nil.
type CohabitationStep struct {
	// Name is the ledger identifier. It is stored in
	// _weft_plugin_<plugin>_migrations.name as a UNIQUE key so re-runs
	// are no-ops.
	Name string

	// Verify asserts the invariant. It MUST be idempotent: callers may
	// invoke it on fresh DBs (host runner just ran its createFreshSchema),
	// on upgraded DBs (host runner just ran migrateSchema), and on
	// reopens (no host work happened this run). Verify MUST NOT mutate
	// host-owned schema, _weft_meta, or any column the host migrator
	// declares as its own.
	Verify func(context.Context, *sql.DB) error
}

// Steps is the registered list of plugin-owned task-domain cohabitation
// checks. Order matters only for diagnostic purposes — each step's
// Verify is independent. New steps append; recorded ledger entries are
// keyed by Name so step renames must include a migration of the ledger.
var Steps = []CohabitationStep{
	{
		Name:   "task_lifecycle_invariants_present",
		Verify: verifyTaskLifecycleInvariants,
	},
	{
		Name:   "task_domain_indexes_present",
		Verify: verifyTaskDomainIndexes,
	},
}

// Run executes every registered cohabitation step against db. It is
// invoked by [wefthq.dev/weft/plugins/weft-local/embeddedstorage]
// immediately after the host's sqlite.New returns, so the host's schema
// is guaranteed to be at its expected SchemaVersion before any plugin
// verification runs.
//
// Run is idempotent: steps already recorded in the ledger short-circuit.
// A new step (added in a later release) becomes the only step the next
// reopen actually executes.
//
// Run NEVER modifies host-owned schema or the _weft_meta row. The only
// rows it writes are its own ledger entries.
func Run(db *sql.DB) error { return RunContext(context.Background(), db) }

func RunContext(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("plugin migration runner: nil db")
	}
	if err := ensureLedger(ctx, db); err != nil {
		return fmt.Errorf("plugin migration runner: ensuring ledger: %w", err)
	}
	for _, step := range Steps {
		applied, err := isStepApplied(ctx, db, step.Name)
		if err != nil {
			return fmt.Errorf("plugin migration runner: probing ledger for %q: %w", step.Name, err)
		}
		if applied {
			continue
		}
		if err := step.Verify(ctx, db); err != nil {
			return fmt.Errorf("plugin migration runner: step %q failed: %w", step.Name, err)
		}
		if err := recordStep(ctx, db, step.Name); err != nil {
			return fmt.Errorf("plugin migration runner: recording step %q: %w", step.Name, err)
		}
	}
	return nil
}

// ensureLedger creates the per-plugin migrations table on first use.
// The table name is constant (folded from PluginName at build time);
// the SQL is therefore safe from injection.
func ensureLedger(ctx context.Context, db *sql.DB) error {
	stmt := `CREATE TABLE IF NOT EXISTS ` + ledgerTable + ` (
		name        TEXT PRIMARY KEY,
		applied_at  TEXT NOT NULL
	)`
	_, err := db.ExecContext(ctx, stmt)
	return err
}

func isStepApplied(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM `+ledgerTable+` WHERE name = ?`,
		name,
	).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func recordStep(ctx context.Context, db *sql.DB, name string) error {
	// core/timefmt.Format is the single source of the canonical fixed-width UTC
	// layout: unlike time.RFC3339Nano it always emits nine fractional digits, so
	// the ledger's string-sorted applied_at column (ORDER BY applied_at, name)
	// never mixes variable-width spellings. The `name` key disambiguates genuine
	// ties; fixed width keeps the primary sort key sound.
	_, err := db.ExecContext(ctx,
		`INSERT INTO `+ledgerTable+` (name, applied_at) VALUES (?, ?)`,
		name,
		timefmt.Format(time.Now()),
	)
	return err
}

// verifyTaskLifecycleInvariants asserts the three task-lifecycle CHECK
// constraints (established by the host's lifecycle-constraints migration)
// are present on the tasks table. The host's Go migrator
// (migrateTasksLifecycleConstraints) is what physically establishes them;
// this verifier just confirms the contract holds before recording the
// step in the plugin ledger.
//
// The verifier is non-destructive: it reads sqlite_master and returns
// an error if the constraints are missing — a later change will move the
// constraint-establishing migrator into the plugin's own schema.go so
// the host's copy can be deleted. Until then this verifier is the
// canary that proves the host's runner did its job before the plugin
// records ownership.
func verifyTaskLifecycleInvariants(ctx context.Context, db *sql.DB) error {
	var ddl string
	err := db.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`,
	).Scan(&ddl)
	if err != nil {
		return fmt.Errorf("reading tasks DDL: %w", err)
	}
	required := []string{
		"status != 'claimed'",
		"status != 'in_progress'",
		"status != 'completed'",
	}
	var missing []string
	for _, want := range required {
		if !strings.Contains(ddl, want) {
			missing = append(missing, want)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf(
			"tasks table missing lifecycle CHECK constraints %v — host migrator should have applied them; got DDL: %s",
			missing, ddl,
		)
	}
	return nil
}

// verifyTaskDomainIndexes asserts the task-domain helper indexes the
// canonical schema declares are present on the shared DB. These are the
// indexes the plugin's task-storage CRUD path depends on for the hot
// list/lookup queries; missing any of them is a deploy-time signal that
// the host runner didn't fully apply the task DDL.
//
// Like verifyTaskLifecycleInvariants, this verifier reads sqlite_master
// only — it doesn't CREATE INDEX. The host's migrator owns creation;
// a later change will shift that ownership to the plugin.
func verifyTaskDomainIndexes(ctx context.Context, db *sql.DB) error {
	required := []string{
		"idx_tasks_epic",
		"idx_tasks_journey",
		"idx_task_progress_task",
		"idx_task_status_log_task",
	}
	for _, name := range required {
		var count int
		err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`,
			name,
		).Scan(&count)
		if err != nil {
			return fmt.Errorf("probing index %q: %w", name, err)
		}
		if count == 0 {
			return fmt.Errorf(
				"task-domain index %q missing — host migrator should have created it",
				name,
			)
		}
	}
	return nil
}

// LedgerTableName returns the per-plugin ledger table name so tests and
// diagnostic tooling can introspect applied-step state without
// depending on the unexported package constant.
func LedgerTableName() string {
	return ledgerTable
}

// AppliedStepNames returns the names of every step recorded in the
// plugin's per-plugin migration ledger, sorted in insertion order. It
// is exposed for tests and diagnostic tooling; production callers
// invoke [Run] which queries the ledger directly.
func AppliedStepNames(db *sql.DB) ([]string, error) {
	rows, err := db.Query(
		`SELECT name FROM ` + ledgerTable + ` ORDER BY applied_at, name`,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}
