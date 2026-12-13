package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func (s *SQLiteStore) readStoredSchemaVersion() (int, error) {
	return storedSchemaVersion(context.Background(), s.db)
}

func storedSchemaVersion(ctx context.Context, q querier) (int, error) {
	var versionStr string
	err := q.QueryRowContext(ctx,
		`SELECT value FROM _weft_meta WHERE key = 'schema_version'`,
	).Scan(&versionStr)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("_weft_meta table exists but has no schema_version entry")
		}
		return 0, fmt.Errorf("reading schema version: %w", err)
	}

	version, err := strconv.Atoi(versionStr)
	if err != nil {
		return 0, fmt.Errorf("invalid schema version %q: %w", versionStr, err)
	}
	return version, nil
}

// verifySchemaVersion completes validation after the journal mode is initialized.
func (s *SQLiteStore) verifySchemaVersion(open schemaMigrationOpen, upgraded bool) error {
	ctx := open.sqlContext()
	version, err := storedSchemaVersion(ctx, s.db)
	if err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("verifySchemaVersion.storedSchemaVersion", s.db, err)
	}
	if err := s.verifyMigrationSource(ctx, s.db); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStepDB("verifySchemaVersion.verifyMigrationSource", s.db, err)
	}
	if version != SchemaVersion {
		if err := s.migrateSchema(version, open); err != nil {
			// DIAGNOSTIC: do not merge
			return diagStepDB("verifySchemaVersion.migrateSchema", s.db, err)
		}
	} else if !upgraded {
		if err := s.migrateTasksLifecycleConstraints(ctx); err != nil {
			// DIAGNOSTIC: do not merge
			return diagStepDB("verifySchemaVersion.migrateTasksLifecycleConstraints", s.db, fmt.Errorf("verifying task lifecycle constraints: %w", err))
		}
	}
	// DIAGNOSTIC: do not merge
	return diagStepDB("verifySchemaVersion.verifyOwnerSchemas", s.db, s.diagVerifyOwnerSchemas())
}

// weftLocalTaskStatusLogColumns are the columns this weft lineage writes to
// task_status_log. The lifecycle repair audit (schema_lifecycle_repair.go)
// inserts into from_status/to_status; an older/foreign weft used
// old_status/new_status instead. Requiring this exact set as a positive check
// is robust to future renames (a missing required column always trips it) and
// avoids false positives from merely-additive columns.
var weftLocalTaskStatusLogColumns = []string{
	"id", "task_id", "from_status", "to_status", "changed_by", "changed_at", "reason",
}

// verifyWeftLocalLineage confirms an existing database was created by this weft
// lineage by checking the actual shape of task_status_log. It returns an
// *IncompatibleDatabaseError when the table exists but is missing any column
// this lineage requires (e.g. a foreign DB carrying old_status/new_status).
//
// It is a no-op when task_status_log is absent: a database at this point always
// has _weft_meta, and a healthy current DB always carries task_status_log, so a
// missing table is left to the existing migration/repair paths rather than
// mislabeled as foreign.
func (s *SQLiteStore) verifyWeftLocalLineage() error {
	return s.verifyLineageOn(context.Background(), s.db)
}

func (s *SQLiteStore) verifyLineageOn(ctx context.Context, q querier) error {
	cols, err := dbTableColumnsOn(ctx, q, "task_status_log")
	if err != nil {
		return fmt.Errorf("inspecting task_status_log columns: %w", err)
	}
	if len(cols) == 0 {
		// Table absent — not a lineage signal we can act on here.
		return nil
	}

	present := make(map[string]bool, len(cols))
	for _, c := range cols {
		present[c] = true
	}

	var missing []string
	for _, want := range weftLocalTaskStatusLogColumns {
		if !present[want] {
			missing = append(missing, want)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	detail := fmt.Sprintf("task_status_log is missing columns %s", strings.Join(missing, ", "))
	if present["old_status"] || present["new_status"] {
		detail += " and carries old_status/new_status (old-monolith shape)"
	}
	return &IncompatibleDatabaseError{Path: s.dbPath, Detail: detail}
}

// dbTableColumns returns the column names of the named table using
// PRAGMA table_info. It returns an empty slice (and nil error) when the table
// does not exist. The table name is a hardcoded identifier supplied by callers,
// never user input (PRAGMA does not accept bind parameters in all builds).
func dbTableColumns(db *sql.DB, table string) ([]string, error) {
	return dbTableColumnsOn(context.Background(), db, table)
}

func dbTableColumnsOn(ctx context.Context, q querier, table string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var cols []string
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

// migrateSchema applies incremental DDL migrations from the given version
// up to SchemaVersion. Returns SchemaVersionMismatchError if the starting
// version has no known migration path.
// migrationStep is a single from→to schema migration. Steps that have no
// in-transaction work (post-tx repairs) use a nil exec.
type migrationStep struct {
	from   int
	to     int
	exec   func(tx *sql.Tx) error
	effect migrationTableEffect
}

var migrationSteps = []migrationStep{
	declareMigration(13, 14, migrateV13ToV14, preservesTables),
	declareMigration(14, 15, migrateV14ToV15, preservesTables),
	declareMigration(15, 16, migrateV15ToV16, preservesTables),
	declareMigration(16, 17, migrateV16ToV17, preservesTables),
	declareMigration(17, 18, migrateV17ToV18, preservesTables),
	declareMigration(18, 19, migrateV18ToV19, preservesTables),
	declareMigration(19, 20, nil, preservesTables), // no-op placeholder for previous version bump
	declareMigration(20, 21, migrateV20ToV21, preservesTables),
	declareMigration(21, 22, migrateV21ToV22, preservesTables),
	declareMigration(22, 23, migrateV22ToV23, preservesTables),
	declareMigration(23, 24, migrateV23ToV24, dropsOrRebuildsTables),
	declareMigration(24, 25, nil, dropsOrRebuildsTables), // post-tx: repair + lifecycle constraints
	declareMigration(25, 26, migrateV25ToV26, preservesTables),
	declareMigration(26, 27, migrateV26ToV27, preservesTables),
	declareMigration(27, 28, migrateV27ToV28, preservesTables),
	declareMigration(28, 29, migrateV28ToV29, preservesTables),
	declareMigration(29, 30, migrateV29ToV30, preservesTables),
	declareMigration(30, 31, nil, dropsOrRebuildsTables),             // post-tx: in_progress CHECK rebuild
	declareMigration(31, 32, migrateV31ToV32, preservesTables),       // work_sessions tables (formerly host v31->v32; formerly plugin nil post-tx)
	declareMigration(32, 33, migrateV32ToV33, preservesTables),       // work_sessions created_at DESC index (formerly host v32->v33; formerly plugin verdict-widen)
	declareMigration(33, 34, nil, dropsOrRebuildsTables),             // post-tx: locked_by add + status enum CHECK drop (formerly plugin v31->v32 post-tx nil)
	declareMigration(34, 35, migrateV34ToV35, dropsOrRebuildsTables), // review_results 'escalate' verdict widen (formerly plugin v32->v33)
	declareMigration(35, 36, migrateV35ToV36, preservesTables),       // projects.process_name (formerly plugin v33->v34)
	declareMigration(36, 37, migrateV36ToV37, preservesTables),       // gate_checkpoints.workspace_uri (durable checkpoint workspace rehydration)
	declareMigration(37, 38, migrateV37ToV38, preservesTables),       // interchange_imports idempotency ledger
	declareMigration(38, 39, migrateV38ToV39, preservesTables),       // work_sessions repo_root index
	declareMigration(39, 40, migrateV39ToV40, dropsOrRebuildsTables), // drop quest ownership: quests/strands/quest_journal moved to core .weft/quest.db
	declareMigration(40, 41, migrateV40ToV41, preservesTables),       // normalize timestamp columns to fixed-width nanosecond format (lexical-sort correctness)
	declareMigration(41, 42, migrateV41ToV42, preservesTables),       // backfill journey-less tasks onto their project's default Backlog journey
	declareMigration(42, 43, migrateV42ToV43, preservesTables),       // persist immutable design authorship for continuity checks
	declareMigration(43, 44, migrateV43ToV44, dropsOrRebuildsTables), // retire unreachable work-session primer/waiver attachment tables
	declareMigration(44, 45, migrateV44ToV45, preservesTables),       // retained decision supersession forward pointer
	declareMigration(45, 46, migrateV45ToV46, preservesTables),       // workspace entities and assignments
	declareMigration(46, 47, migrateV46ToV47, preservesTables),       // indexes for project-scoped reads
	declareMigration(47, 48, migrateV47ToV48, preservesTables),       // worker liveness pulses, keyed by project root
	declareMigration(48, 49, migrateV48ToV49, preservesTables),       // transactional worker escalation intents
	declareMigration(49, 50, migrateV49ToV50, preservesTables),       // task_queue terminal_at (terminal dispatch end time)
	declareMigration(50, 51, migrateV50ToV51, preservesTables),       // gate_checkpoints required_engine and model (escalation engine carriage)
	declareMigration(51, 52, migrateV51ToV52, dropsOrRebuildsTables), // session loss vocabulary and checkpoint execution identity
	declareMigration(52, 53, migrateV52ToV53, preservesTables),       // persisted queue generation and checkpoint fencing reference
	declareMigration(53, 54, migrateV53ToV54, preservesTables),       // evidence-based dispatch work-session repair
	declareMigration(54, 55, migrateV54ToV55, preservesTables),       // durable completion-lock acquisition
	declareMigration(55, 56, migrateV55ToV56, dropsOrRebuildsTables),
	declareMigration(56, 57, migrateV56ToV57, dropsOrRebuildsTables), // scoreless structural design review evidence
	declareMigration(57, 58, migrateV57ToV58, preservesTables),       // independent attestations and frozen legacy approval cutover
	declareMigration(58, 59, migrateV58ToV59, preservesTables),       // pool admission identity and independent acquisition epoch
	declareMigration(59, 60, migrateV59ToV60, preservesTables),       // non-expiring ad hoc task guards and exact effect receipts
	declareMigration(60, 61, migrateV60ToV61, preservesTables),       // checkpoint command identity and gate invocations
	declareMigration(61, 62, migrateV61ToV62, preservesTables),       // retained dispatch lifecycle evidence and ownership
	declareMigration(62, 63, migrateV62ToV63, dropsOrRebuildsTables), // shared task-execution acquisition fencing
	declareMigration(63, 64, migrateV63ToV64, dropsOrRebuildsTables), // signed ad hoc effects and retained cancellation slots
	declareMigration(64, 65, migrateV64ToV65, preservesTables),       // immutable worker grant representation
	declareMigration(65, 66, migrateV65ToV66, preservesTables),       // inactive native decision repository
	declareMigration(66, 67, migrateV66ToV67, preservesTables),       // inactive decision consumption claims
	declareMigration(67, 68, migrateV67ToV68, dropsOrRebuildsTables), // durable scheduler reservation resolution
	declareMigration(68, 69, migrateV68ToV69, dropsOrRebuildsTables), // exact selection cancellation receipts
	declareMigration(69, 70, migrateV69ToV70, preservesTables),       // retained process custody
}

func (s *SQLiteStore) migrateSchema(from int, opens ...schemaMigrationOpen) (retErr error) {
	if from > SchemaVersion {
		return &SchemaVersionMismatchError{Have: from, Want: SchemaVersion}
	}

	// BEGIN migration admission context
	open := schemaMigrationOpen{context: context.Background(), beforeWAL: true}
	if len(opens) != 0 {
		open = opens[0]
	}
	ctx := open.sqlContext()
	// END migration admission context

	// Disable foreign-key enforcement for the duration of the migration, then
	// restore it. Table-rebuild steps (RENAME/CREATE/INSERT/DROP — e.g.
	// migrateV23ToV24, migrateV34ToV35) drop and recreate a table that child
	// tables reference via ON DELETE CASCADE; with FK enforcement on, the DROP
	// cascade-deletes those child rows (silent data loss). This mirrors the
	// canonical migrateTasksLifecycleConstraints, which also runs its rebuild
	// under PRAGMA foreign_keys=OFF.
	//
	// PRAGMA foreign_keys is connection-local AND a no-op while a transaction
	// is active, so it MUST be set on the same physical connection that the
	// migration transaction runs on, BEFORE that transaction begins. We grab a
	// dedicated *sql.Conn so the PRAGMA and the BeginTx are guaranteed to share
	// one connection rather than relying on the pool's MaxOpenConns(1) behavior.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquiring migration connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return fmt.Errorf("disabling FK for schema migration: %w", err)
	}
	// Restore FK enforcement after the transaction has fully resolved (commit
	// or rollback). Restoring it while the tx is still open would be a no-op.
	// Surface a restore failure only when the migration itself otherwise
	// succeeded: returning the connection to the pool with FK enforcement still
	// disabled would silently weaken integrity for every subsequent caller, so
	// it must not be swallowed.
	defer func() {
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA foreign_keys=ON`); err != nil && retErr == nil {
			retErr = fmt.Errorf("restoring FK enforcement after schema migration: %w", err)
		}
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// BEGIN reserved migration admission
	from, err = s.admitSchemaMigration(open, tx)
	if err != nil || from == SchemaVersion {
		return err
	}
	// END reserved migration admission

	if err := runSchemaPreparation(tx, from); err != nil {
		return err
	}

	version := from
	for version < SchemaVersion {
		step, ok := lookupMigrationStep(version)
		if !ok {
			return &SchemaVersionMismatchError{Have: from, Want: SchemaVersion}
		}
		// Dispatch successor-shape replay belongs to the current schema owner,
		// not to amendments of immutable released migration bodies.
		handled, err := ensureSchedulerDispatchReplay(tx, version)
		if err != nil {
			return err
		}
		if step.exec != nil && !handled {
			if err := step.exec(tx); err != nil {
				return err
			}
		}
		version = step.to
	}

	// BEGIN deferred migration work
	if needsLegacyLifecycle(from) {
		if err := runLegacyLifecycleMigration(tx); err != nil {
			return fmt.Errorf("adding task lifecycle constraints: %w", err)
		}
	}
	// END deferred migration work

	if _, err := tx.Exec(
		`UPDATE _weft_meta SET value = ? WHERE key = 'schema_version'`,
		strconv.Itoa(SchemaVersion),
	); err != nil {
		return fmt.Errorf("updating schema version: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	if from < 55 {
		s.reportLegacyCompletionLocks(ctx, conn, "migration")
	}
	return nil
}

func lookupMigrationStep(from int) (migrationStep, bool) {
	for _, step := range migrationSteps {
		if step.from == from {
			return step, true
		}
	}
	return migrationStep{}, false
}
