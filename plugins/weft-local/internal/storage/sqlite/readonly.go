package sqlite

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"wefthq.dev/weft/internal/sqliteguard"
)

// NewReadOnly opens an existing weft SQLite database without mutating it.
//
// This is the operator-safe dry-run entry path: it never creates the database,
// parent directories, schemas, migrations, WAL state, or cohabitation ledgers.
// The returned store has export disabled and supports read methods; write
// methods are intentionally left to fail at the SQLite layer via mode=ro and
// PRAGMA query_only=ON.
//
// Because the connection uses immutable=1 (required to avoid creating WAL/SHM
// sidecar files), SQLite assumes the file does not change while it is open.
// Run it against a quiesced database or a copy: a concurrent writer can make
// reads stale or inconsistent, and un-checkpointed WAL content is not visible.
// Callers that surface this path to operators should warn when a non-empty
// -wal sidecar is present.
func NewReadOnly(dbPath string) (store *SQLiteStore, err error) {
	guard, err := lockSQLiteProject(dbPath, false)
	if err != nil {
		return nil, err
	}
	defer func() { finishSQLiteProjectOpen(guard, store) }()
	info, err := os.Stat(dbPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("opening read-only database %q: file does not exist", dbPath)
		}
		return nil, fmt.Errorf("checking read-only database %q: %w", dbPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("opening read-only database %q: path is a directory", dbPath)
	}

	db, boundary, err := sqliteguard.Open(readOnlyDSN(dbPath), "decision_migration_control", []string{"PRAGMA query_only=ON", "PRAGMA busy_timeout=5000"})
	if err != nil {
		return nil, fmt.Errorf("opening read-only database: %w", err)
	}
	db.SetMaxOpenConns(1)

	s := &SQLiteStore{
		db:            db,
		dbPath:        dbPath,
		projectRoot:   "",
		exportEnabled: false,
	}
	if err := s.verifyReadOnlySchema(context.Background(), s.verifyWeftLocalLineage); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := checkDecisionMigrationOpen(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	boundary.Enable()
	return s, nil
}

func readOnlyDSN(dbPath string) string {
	// immutable=1 prevents SQLite from creating WAL/SHM sidecars while reading
	// a WAL-mode database, preserving the operator dry-run no-mutation contract.
	return readOnlySQLiteURI(dbPath, "mode=ro&immutable=1")
}

func readOnlySQLiteURI(dbPath, query string) string {
	return "file:" + (&url.URL{Path: dbPath}).EscapedPath() + "?" + query
}

func (s *SQLiteStore) verifyReadOnlySchema(ctx context.Context, verifyLineage func() error) error {
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='_weft_meta'`,
	).Scan(&count)
	if err != nil {
		return fmt.Errorf("checking for _weft_meta table: %w", err)
	}
	if count == 0 {
		return fmt.Errorf("not a weft database %q: missing _weft_meta table", s.dbPath)
	}

	version, err := storedSchemaVersion(ctx, s.db)
	if err != nil {
		return err
	}
	if err := verifyLineage(); err != nil {
		return err
	}
	if version != SchemaVersion {
		return &SchemaVersionMismatchError{Have: version, Want: SchemaVersion}
	}
	return nil
}
