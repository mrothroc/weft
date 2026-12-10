package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/quest/migrate"
)

// InspectLegacyComparison runs only on a private, disposable copy. SQLite can
// recover a rollback journal and rebuild WAL shared memory on that copy.
func InspectLegacyComparison(ctx context.Context, path string) (_ LegacyStoreState, _ []migrate.StoreTableEvidence, err error) {
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=rw&_pragma=busy_timeout(500)"))
	if err != nil {
		return LegacyStoreState{}, nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := beginStoreTx(ctx, db, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return LegacyStoreState{}, nil, err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, rollbackErr)
		}
	}()
	var integrity string
	if err := tx.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return LegacyStoreState{}, nil, err
	}
	if integrity != "ok" {
		return LegacyStoreState{}, nil, fmt.Errorf("integrity check: %s", integrity)
	}
	state, err := inspectLegacyOn(ctx, path, tx)
	if err != nil || state.Version == 0 {
		return state, nil, errors.Join(err, errors.New("cannot establish a recognized weft-local catalog"))
	}
	names, err := legacyPayloadTables(ctx, tx)
	if err != nil {
		return state, nil, err
	}
	tables := make([]migrate.StoreTableEvidence, 0, len(names))
	for _, name := range names {
		table, err := inspectLegacyTable(ctx, tx, name)
		if err != nil {
			return state, nil, err
		}
		tables = append(tables, table)
	}
	return state, tables, nil
}

func inspectLegacyTable(ctx context.Context, tx querier, name string) (migrate.StoreTableEvidence, error) {
	table := migrate.StoreTableEvidence{Name: name}
	identifier := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	columns, err := dbTableColumnsOn(ctx, tx, identifier)
	if err != nil {
		return table, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+identifier).Scan(&table.Count); err != nil {
		return table, err
	}
	for _, field := range []struct {
		name string
		dst  **time.Time
	}{{"created_at", &table.Created}, {"updated_at", &table.Updated}} {
		if hasLegacyColumns(columns, field.name) {
			*field.dst, err = latestLegacyTime(ctx, tx, identifier, field.name)
			if err != nil {
				return table, err
			}
		}
	}
	return table, nil
}

func latestLegacyTime(ctx context.Context, tx querier, table, column string) (_ *time.Time, err error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+column+" FROM "+table+" WHERE "+column+" IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var latest time.Time
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		stamp, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return nil, nil
		}
		if stamp.After(latest) {
			latest = stamp.UTC()
		}
	}
	if latest.IsZero() {
		return nil, rows.Err()
	}
	return &latest, rows.Err()
}
