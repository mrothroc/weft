package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// ExportForMaintenance is only for the ownership migration's source inventory.
// It does not initialize, repair, mint, audit, recover, settle or delete. Its
// existing-file connection is query-only, and all owned tables share one read
// transaction. The returned bytes are owner-encoded data, never effect authority.
func (s *Store) ExportForMaintenance(ctx context.Context) (json.RawMessage, error) {
	return s.exportForMaintenance(ctx, nil)
}

func (s *Store) openMaintenanceExport(ctx context.Context) (db *sql.DB, err error) {
	if !filepath.IsAbs(s.path) || filepath.Clean(s.path) != s.path {
		return nil, ErrConflict
	}
	if _, err = os.Stat(s.path); errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	db, err = sql.Open("sqlite", sqliteuri.File(s.path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = db.PingContext(ctx); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

type maintenanceSchemaObject struct {
	Type string `json:"type"`
	Name string `json:"name"`
	SQL  string `json:"sql"`
}

type maintenanceTable struct {
	Name    string                    `json:"name"`
	Schema  string                    `json:"schema"`
	Objects []maintenanceSchemaObject `json:"objects"`
	Columns []string                  `json:"columns"`
	Rows    [][]any                   `json:"rows"`
}

func (s *Store) exportForMaintenance(ctx context.Context, observed func(string)) (raw json.RawMessage, err error) {
	db, err := s.openMaintenanceExport(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() {
		e := tx.Rollback()
		if !errors.Is(e, sql.ErrTxDone) {
			err = errors.Join(err, e)
		}
	}()
	// This inventory contains only this owner's declarations. Missing optional
	// historical tables are represented by absence, never created or repaired.
	names := []string{"_dispatch_admission_meta", "dispatch_admissions", "dispatch_enqueue_submissions", "dispatch_enqueue_attempts", "dispatch_admission_session_fences", "dispatch_admission_recoveries", "dispatch_provider_evidence", "dispatch_preparations", "dispatch_provider_handles", "dispatch_scheduler_capacity", "dispatch_placement_terminal_observations"}
	tables := []maintenanceTable{}
	for _, name := range names {
		table := maintenanceTable{Name: name, Columns: []string{}, Rows: [][]any{}, Objects: []maintenanceSchemaObject{}}
		var objectType string
		e := tx.QueryRowContext(ctx, "SELECT type,sql FROM sqlite_master WHERE name=? AND type IN ('table','view','index')", name).Scan(&objectType, &table.Schema)
		if errors.Is(e, sql.ErrNoRows) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if objectType != "table" {
			return nil, ErrConflict
		}
		if !utf8.ValidString(table.Schema) {
			return nil, ErrConflict
		}
		objects, e := tx.QueryContext(ctx, `SELECT type,name,COALESCE(sql,'') FROM sqlite_master WHERE tbl_name=? ORDER BY type,name`, name)
		if e != nil {
			return nil, e
		}
		for objects.Next() {
			var object maintenanceSchemaObject
			if e = objects.Scan(&object.Type, &object.Name, &object.SQL); e != nil {
				return nil, errors.Join(e, objects.Close())
			}
			if !utf8.ValidString(object.Name) || !utf8.ValidString(object.SQL) {
				return nil, errors.Join(ErrConflict, objects.Close())
			}
			table.Objects = append(table.Objects, object)
		}
		if e = errors.Join(objects.Err(), objects.Close()); e != nil {
			return nil, e
		}

		// Query the exact owner-selected table; column order/types remain bound to
		// its original schema. No caller-provided SQL or selection is accepted.
		columns, e := tx.QueryContext(ctx, "PRAGMA table_info("+name+")")
		if e != nil {
			return nil, e
		}
		projection := []string{}
		for columns.Next() {
			var cid, notnull, pk int
			var column, kind string
			var defaultValue any
			if e = columns.Scan(&cid, &column, &kind, &notnull, &defaultValue, &pk); e != nil {
				return nil, errors.Join(e, columns.Close())
			}
			if !utf8.ValidString(column) {
				return nil, errors.Join(ErrConflict, columns.Close())
			}
			table.Columns = append(table.Columns, column)
			projection = append(projection, `"`+strings.ReplaceAll(column, `"`, `""`)+`"`)
		}
		if e = errors.Join(columns.Err(), columns.Close()); e != nil {
			return nil, e
		}
		rows, e := tx.QueryContext(ctx, "SELECT "+strings.Join(projection, ",")+" FROM "+name+" ORDER BY rowid")
		if e != nil {
			return nil, e
		}
		for rows.Next() {
			values := make([]any, len(table.Columns))
			dest := make([]any, len(values))
			for i := range dest {
				dest[i] = &values[i]
			}
			if e = rows.Scan(dest...); e != nil {
				return nil, errors.Join(e, rows.Close())
			}
			for i, v := range values {
				if text, ok := v.(string); ok && !utf8.ValidString(text) {
					return nil, errors.Join(ErrConflict, rows.Close())
				}
				if b, ok := v.([]byte); ok {
					values[i] = append([]byte{}, b...)
				}
			}
			table.Rows = append(table.Rows, values)
		}
		if e = errors.Join(rows.Err(), rows.Close()); e != nil {
			return nil, e
		}
		tables = append(tables, table)
		if observed != nil {
			observed(name)
		}
	}
	if len(tables) == 0 {
		return nil, ErrNotFound
	}
	if tables[0].Name != "_dispatch_admission_meta" {
		return nil, ErrConflict
	}
	clear, e := maintenancePrerequisiteOn(ctx, tx)
	if e != nil {
		return nil, e
	}
	return json.Marshal(struct {
		Version            int                `json:"version"`
		Tables             []maintenanceTable `json:"tables"`
		PreconditionsClear bool               `json:"preconditions_clear"`
	}{1, tables, clear})
}
