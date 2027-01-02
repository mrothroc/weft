// Package controllerstore owns durable reconciliation quotas in the source
// project's daemon.db. Admission keys remain recorded after usage ages out.
package controllerstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE _controller_meta (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), version INTEGER NOT NULL
);
INSERT INTO _controller_meta(singleton,version) VALUES(1,1);
CREATE TABLE controller_admissions (
 kind TEXT NOT NULL, entity_id TEXT NOT NULL, admission_key TEXT NOT NULL,
 timeout_ns INTEGER NOT NULL CHECK(timeout_ns>0),
 settled_at TEXT, used_ns INTEGER,
 PRIMARY KEY(kind,entity_id,admission_key),
 CHECK((settled_at IS NULL) = (used_ns IS NULL) AND used_ns >= 0)
);
CREATE INDEX controller_window ON controller_admissions(kind,entity_id,settled_at);`

// Open initializes controller tables at a trusted absolute daemon.db path.
func Open(ctx context.Context, path string) (*Store, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("controller store requires an absolute path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if err := inboxschema.Probe(ctx, path, 0); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	// BEGIN IMMEDIATE serializes quota reads with competing admissions, even
	// across independent controllers opening the same shared database.
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=rw&_txlock=immediate&_pragma=busy_timeout(5000)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err = s.write(ctx, func(tx *sql.Tx) error {
		// Never recreate a missing ledger as empty and lose outstanding holds.
		var tables int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
 WHERE type='table' AND name IN ('_controller_meta','controller_admissions')`).Scan(&tables); err != nil {
			return err
		}
		switch tables {
		case 0:
			_, err := tx.ExecContext(ctx, schema)
			return err
		case 1:
			return errors.New("incomplete controller schema")
		}
		var version int
		if err := tx.QueryRowContext(ctx, "SELECT version FROM _controller_meta WHERE singleton=1").Scan(&version); err != nil {
			return err
		}
		if version != 1 {
			return fmt.Errorf("unsupported controller schema version %d", version)
		}
		return nil
	}); err != nil {
		return nil, inboxschema.CloseRejected(db, err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = inboxschema.CheckCatalog(ctx, tx); err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
