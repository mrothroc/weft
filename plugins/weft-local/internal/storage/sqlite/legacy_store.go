package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

// LegacyStoreState describes the historical SQLite file observed by weft-local.
type LegacyStoreState struct {
	Version     int
	Populated   bool
	QuestStatus string
}

// InspectLegacyStore reads an existing file without initializing or migrating it.
func InspectLegacyStore(ctx context.Context, path string, immutable bool) (_ LegacyStoreState, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	query := "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(500)"
	if immutable {
		query += "&immutable=1"
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path, query))
	if err != nil {
		return LegacyStoreState{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := beginStoreTx(ctx, db, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return LegacyStoreState{}, err
	}
	defer func() {
		// Context cancellation can already have rolled back this read transaction.
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, rollbackErr)
		}
	}()
	return inspectLegacyOn(ctx, path, tx)
}

func inspectLegacyOn(ctx context.Context, path string, q querier) (LegacyStoreState, error) {
	var state LegacyStoreState
	meta, err := schemaMetadataExists(ctx, q)
	if err != nil {
		return state, err
	}
	project, err := dbTableColumnsOn(ctx, q, "projects")
	if err != nil {
		return state, err
	}
	tasks, err := dbTableColumnsOn(ctx, q, "tasks")
	if err != nil {
		return state, err
	}
	if !meta && (len(project) == 0 || len(tasks) == 0) {
		return state, nil
	}
	if !meta || !hasLegacyColumns(project, "id", "name", "created_at") || !hasLegacyColumns(tasks, "id", "title", "created_at") {
		return state, errors.New("the weft-local catalog is incomplete or unrecognized")
	}
	state.Version, err = storedSchemaVersion(ctx, q)
	if err != nil || state.Version < 1 {
		return state, errors.Join(err, errors.New("there is no valid version stamp"))
	}
	source := SQLiteStore{dbPath: path}
	if err := source.verifyMigrationSource(ctx, q); err != nil {
		return state, err
	}
	if err := checkDecisionMigrationOpenOn(ctx, q); err != nil {
		return state, err
	}
	tables, err := legacyPayloadTables(ctx, q)
	if err != nil {
		return state, err
	}
	questTables := 0
	questPopulated := false
	for _, table := range tables {
		var populated bool
		identifier := "\"" + strings.ReplaceAll(table, "\"", "\"\"") + "\""
		if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+identifier+" LIMIT 1)").Scan(&populated); err != nil {
			return state, err
		}
		state.Populated = state.Populated || populated
		switch table {
		case "quests", "strands", "quest_journal":
			questTables++
			questPopulated = questPopulated || populated
		}
	}
	switch {
	case questTables == 0:
		state.QuestStatus = "absent"
	case questTables != 3:
		state.QuestStatus = "incomplete"
	case questPopulated:
		state.QuestStatus = "pending"
	default:
		state.QuestStatus = "empty"
	}
	return state, nil
}

func hasLegacyColumns(columns []string, wanted ...string) bool {
	known := make(map[string]bool, len(columns))
	for _, column := range columns {
		known[column] = true
	}
	for _, name := range wanted {
		if !known[name] {
			return false
		}
	}
	return true
}

func legacyPayloadTables(ctx context.Context, q querier) (_ []string, err error) {
	rows, err := q.QueryContext(ctx, "SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, err
		}
		switch table {
		case "_weft_meta", "decision_migration_control", "_weft_plugin_weft_local_migrations":
			continue
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

// WithLegacyStoreReservation checks the historic lineage and owner before doing
// work beneath its existing SQLite writer reservation. The work does not write
// to this connection.
func WithLegacyStoreReservation(ctx context.Context, path string, check func(LegacyStoreState) error, effect func() error) (err error) {
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=rw&_pragma=busy_timeout(0)"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	return sqliteguard.WithSourceFileEffect(ctx, db, func(ctx context.Context, conn *sql.Conn) error {
		state, err := inspectLegacyOn(ctx, path, conn)
		if err != nil {
			return err
		}
		if !state.Populated {
			return errors.New("the legacy store changed after inspection")
		}
		if _, err := schemaRequiresBackup(state.Version); err != nil {
			return fmt.Errorf("unsupported legacy schema: %w", err)
		}
		return check(state)
	}, effect)
}

// LegacyVersionSupported checks the registered historical upgrade chain.
func LegacyVersionSupported(version int) bool {
	_, err := schemaRequiresBackup(version)
	return err == nil
}

// CheckStandaloneSnapshot verifies the staged SQLite image before publication.
func CheckStandaloneSnapshot(ctx context.Context, path string) (err error) {
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&immutable=1"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New(result)
	}
	return nil
}
