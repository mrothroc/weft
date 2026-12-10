package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"os"
)

// NewInspection reads a live, existing store without migrations or logical
// mutation. Unlike the quiesced dry-run opener it sees committed WAL data and
// uses native SQLite locking; SQLite may manage its own WAL/SHM companions.
func NewInspection(dbPath string) (*SQLiteStore, error) {
	return NewInspectionContext(context.Background(), dbPath)
}

// NewInspectionContext applies the caller's context to the read-only schema checks.
func NewInspectionContext(ctx context.Context, dbPath string) (store *SQLiteStore, err error) {
	guard, err := lockSQLiteProject(dbPath, false)
	if err != nil {
		return nil, err
	}
	defer func() { finishSQLiteProjectOpen(guard, store) }()
	info, err := os.Lstat(dbPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("inspection requires an existing regular store")
	}
	db, err := sql.Open("sqlite", readOnlySQLiteURI(dbPath, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			err = errors.Join(err, db.Close())
		}
	}()
	s := &SQLiteStore{db: db, dbPath: dbPath, exportEnabled: false}
	if err = s.verifyReadOnlySchema(ctx, func() error { return s.verifyLineageOn(ctx, s.db) }); err != nil {
		return nil, err
	}
	return s, nil
}
