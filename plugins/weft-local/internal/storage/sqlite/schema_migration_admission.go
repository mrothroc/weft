package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/sqliteguard"
)

// MigrationBackupError is the typed refusal returned by the store opener.
type MigrationBackupError = sqliteguard.MigrationBackupError

type migrationTableEffect uint8

const (
	preservesTables migrationTableEffect = iota + 1
	dropsOrRebuildsTables
)

func declareMigration(from, to int, exec func(*sql.Tx) error, effect migrationTableEffect) migrationStep {
	return migrationStep{from: from, to: to, exec: exec, effect: effect}
}

type migrationSideWork struct {
	exec   func(*sql.Tx) error
	effect migrationTableEffect
}

var preDispatchSchemaWork = struct {
	exec   func(*sql.Tx, int) error
	effect migrationTableEffect
}{
	exec:   preparePreDispatchMigration,
	effect: dropsOrRebuildsTables,
}

var legacyTaskSchemaWork = migrationSideWork{
	exec:   rebuildLegacyTaskSchema,
	effect: dropsOrRebuildsTables,
}

func needsLegacyLifecycle(from int) bool { return from < 34 }

func runSchemaPreparation(tx *sql.Tx, from int) error {
	if from < 61 {
		return preDispatchSchemaWork.exec(tx, from)
	}
	return nil
}

func runLegacyLifecycleMigration(tx *sql.Tx) error {
	return legacyTaskSchemaWork.exec(tx)
}

func (s *SQLiteStore) verifyMigrationSource(ctx context.Context, q querier) error {
	if err := s.verifyLineageOn(ctx, q); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStep("verifyMigrationSource.verifyLineage", err)
	}
	if err := s.verifySchedulerReservationHistoryOn(ctx, q); err != nil {
		// DIAGNOSTIC: do not merge
		return diagStep("verifyMigrationSource.verifySchedulerReservationHistory", err)
	}
	return nil
}

func schemaRequiresBackup(from int) (bool, error) {
	needsBackup := false
	for _, work := range []struct {
		pending bool
		effect  migrationTableEffect
	}{
		{from < 61, preDispatchSchemaWork.effect},
		{needsLegacyLifecycle(from), legacyTaskSchemaWork.effect},
	} {
		if work.pending {
			switch work.effect {
			case dropsOrRebuildsTables:
				needsBackup = true
			case preservesTables:
			default:
				return false, fmt.Errorf("missing table-effect declaration for schema upgrade from v%d", from)
			}
		}
	}
	if from > SchemaVersion {
		return false, &SchemaVersionMismatchError{Have: from, Want: SchemaVersion}
	}
	bySource := make(map[int]migrationStep, len(migrationSteps))
	for _, step := range migrationSteps {
		if _, duplicate := bySource[step.from]; duplicate {
			return false, fmt.Errorf("duplicate schema migration from v%d", step.from)
		}
		bySource[step.from] = step
	}
	for version := from; version < SchemaVersion; {
		step, ok := bySource[version]
		if !ok {
			return false, &SchemaVersionMismatchError{Have: from, Want: SchemaVersion}
		}
		if step.to != version+1 {
			return false, fmt.Errorf("invalid schema migration from v%d to v%d", step.from, step.to)
		}
		switch step.effect {
		case dropsOrRebuildsTables:
			needsBackup = true
		case preservesTables:
		default:
			return false, fmt.Errorf("missing table-effect declaration for schema migration from v%d to v%d", step.from, step.to)
		}
		version = step.to
	}
	return needsBackup, nil
}

type schemaMigrationOpen struct {
	context          context.Context // backup deadline and progress
	operationContext context.Context // initialization SQL
	beforeWAL        bool
}

func (open schemaMigrationOpen) sqlContext() context.Context {
	if open.operationContext != nil {
		return open.operationContext
	}
	return context.Background()
}

func (s *SQLiteStore) upgradeBeforeWAL(open schemaMigrationOpen) (bool, error) {
	ctx := open.sqlContext()
	exists, err := schemaMetadataExists(ctx, s.db)
	if err != nil || !exists {
		// DIAGNOSTIC: do not merge
		return false, diagStepDB("upgradeBeforeWAL.schemaMetadataExists", s.db, err)
	}
	from, err := storedSchemaVersion(ctx, s.db)
	if err != nil || from == SchemaVersion {
		// DIAGNOSTIC: do not merge
		return false, diagStepDB("upgradeBeforeWAL.storedSchemaVersion", s.db, err)
	}
	if err := s.verifyMigrationSource(ctx, s.db); err != nil {
		// DIAGNOSTIC: do not merge
		return false, diagStepDB("upgradeBeforeWAL.verifyMigrationSource", s.db, err)
	}
	required, err := schemaRequiresBackup(from)
	if err != nil || !required {
		// DIAGNOSTIC: do not merge
		return false, diagStepDB("upgradeBeforeWAL.schemaRequiresBackup", s.db, err)
	}
	open.beforeWAL = true
	// DIAGNOSTIC: do not merge
	return true, diagStepDB("upgradeBeforeWAL.migrateSchema", s.db, s.migrateSchema(from, open))
}

func schemaMetadataExists(ctx context.Context, q querier) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='_weft_meta')`).Scan(&exists)
	return exists, err
}

func (s *SQLiteStore) admitSchemaMigration(open schemaMigrationOpen, tx *sql.Tx) (int, error) {
	ctx := open.sqlContext()
	if err := checkDecisionMigrationOpenOn(ctx, tx); err != nil {
		return 0, err
	}
	if err := s.verifyMigrationSource(ctx, tx); err != nil {
		return 0, err
	}
	from, err := storedSchemaVersion(ctx, tx)
	if err != nil || from == SchemaVersion {
		return from, err
	}
	required, err := schemaRequiresBackup(from)
	if err != nil || !required {
		return from, err
	}
	if !open.beforeWAL {
		return 0, fmt.Errorf("store now requires a pre-migration backup; retry opening %q", s.dbPath)
	}
	var sequence int
	var database, source string
	if err := tx.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&sequence, &database, &source); err != nil {
		return 0, err
	}
	if database != "main" || source == "" {
		return 0, &sqliteguard.MigrationBackupError{SourcePath: s.dbPath, SourceVersion: from, Cause: errors.New("source has no durable SQLite main file")}
	}
	backup, err := sqliteguard.BackupBeforeMigration(open.context, source, from)
	if err != nil {
		return 0, err
	}
	message := fmt.Sprintf("weft-local backed up schema v%d to %q before migration", from, backup)
	if progress := plugin.ProgressFromContext(open.context); progress != nil {
		progress(message)
	} else {
		_, _ = fmt.Fprintln(os.Stderr, message)
	}
	return from, nil
}

// verifySchedulerReservationHistory runs before any schema repair, including
// restamped known schemas. Unused historical stores retain their old repair
// behavior; a store which committed v2 receipts must retain that evidence.
func (s *SQLiteStore) verifySchedulerReservationHistoryOn(ctx context.Context, q querier) error {
	var marker string
	err := q.QueryRowContext(ctx, "SELECT value FROM _weft_meta WHERE key='scheduler_reservation_history'").Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	refuse := func() error {
		return &IncompatibleDatabaseError{Path: s.dbPath, Detail: "retained scheduler reservation evidence is missing or incompatible; restore an authority-consistent store"}
	}
	if marker != "1" {
		return refuse()
	}
	var actual string
	if err = q.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name='dispatch_session_reservations'").Scan(&actual); err != nil {
		return refuse()
	}
	expected, _, _ := strings.Cut(schedulerReservationDDL, ";")
	if normalizedDispatchDDL(actual) != normalizedDispatchDDL(expected) {
		return refuse()
	}
	return nil
}
