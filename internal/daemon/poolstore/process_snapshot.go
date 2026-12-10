package poolstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// ReadProcessHolds lists the core store's process holds from a read-only
// connection. An operator listing must not create daemon.db, initialize the
// pool catalog in a database another owner created, or wait on the daemon's
// writer, so an absent database or an absent pool catalog lists nothing. A
// catalog with an unsupported schema version is an error, not an empty list.
func ReadProcessHolds(ctx context.Context, canonicalRoot string) ([]ProcessHold, error) {
	if !filepath.IsAbs(canonicalRoot) {
		return nil, fmt.Errorf("%w: pool store requires an absolute canonical project root", ErrInvalid)
	}
	root, err := filepath.EvalSymlinks(canonicalRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve pool project root: %w", err)
	}
	if root != canonicalRoot {
		return nil, fmt.Errorf("%w: pool project root is not canonical", ErrInvalid)
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	// #nosec G703 -- The caller supplies the canonical project root.
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=busy_timeout(5000)"))
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, root: root}
	holds, err := s.readProcessHolds(ctx)
	return holds, errors.Join(err, db.Close())
}

func (s *Store) readProcessHolds(ctx context.Context) ([]ProcessHold, error) {
	var catalog bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='_pool_meta')`).Scan(&catalog)
	if err != nil || !catalog {
		return nil, err
	}
	var version string
	err = s.db.QueryRowContext(ctx, `SELECT value FROM _pool_meta WHERE key='schema_version'`).Scan(&version)
	if err != nil {
		return nil, err
	}
	if version != schemaVersion {
		return nil, &SchemaError{Reason: fmt.Sprintf("unsupported version %q", version)}
	}
	return s.ListProcessHolds(ctx)
}
