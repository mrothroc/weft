package runstate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/google/uuid"
)

const schema = `CREATE TABLE IF NOT EXISTS _run_state_meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS run_states(
 run_id TEXT PRIMARY KEY, schema_version INTEGER NOT NULL, revision INTEGER NOT NULL,
 scope_id TEXT NOT NULL,subject_owner TEXT NOT NULL,subject_store TEXT NOT NULL,task_ref TEXT,
 author_ref TEXT NOT NULL,workflow_name TEXT NOT NULL,workflow_version TEXT NOT NULL,workflow_sha256 TEXT NOT NULL,
 state_json BLOB NOT NULL,updated_at TEXT NOT NULL,handoff_json BLOB);
CREATE INDEX IF NOT EXISTS run_states_subject ON run_states(scope_id,subject_owner,subject_store,task_ref);`

func (s *Store) Initialize(ctx context.Context) error {
	db, err := s.open(ctx, true)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return immediate(ctx, db, func(conn *sql.Conn) error {
		present, err := schemaPresent(ctx, conn)
		if err != nil {
			return err
		}
		if present {
			var version string
			if err := conn.QueryRowContext(ctx, `SELECT value FROM _run_state_meta WHERE key='schema_version'`).Scan(&version); err != nil {
				return err
			}
			if version == "1" {
				if _, err := conn.ExecContext(ctx, `ALTER TABLE run_states ADD COLUMN handoff_json BLOB`); err != nil {
					return err
				}
				if _, err := conn.ExecContext(ctx, `UPDATE _run_state_meta SET value='2' WHERE key='schema_version'`); err != nil {
					return err
				}
			}
			return checkSchema(ctx, conn)
		}
		if _, err := conn.ExecContext(ctx, schema); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO _run_state_meta(key,value) VALUES('schema_version','2'),('store_id',?)`, uuid.NewString())
		return err
	})
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// schemaPresent reports whether this daemon.db holds the run-state schema. The
// database is shared with other bounded contexts, so it can exist without it.
func schemaPresent(ctx context.Context, q rowReader) (bool, error) {
	var exists int
	err := retryTransient(ctx, func() error {
		return q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='_run_state_meta'`).Scan(&exists)
	})
	if err != nil {
		return false, err
	}
	return exists != 0, nil
}

// checkReadSchema is checkSchema for a cold read: a database without the
// run-state schema holds no record, and the read creates nothing.
func checkReadSchema(ctx context.Context, q rowReader) error {
	present, err := schemaPresent(ctx, q)
	if err != nil {
		return err
	}
	if !present {
		return ErrNotFound
	}
	return checkSchema(ctx, q)
}

func checkSchema(ctx context.Context, q rowReader) error {
	return retryTransient(ctx, func() error {
		var version, id string
		if err := q.QueryRowContext(ctx, `SELECT value FROM _run_state_meta WHERE key='schema_version'`).Scan(&version); err != nil {
			return err
		}
		if version != "2" {
			return fmt.Errorf("unsupported run-state schema %q", version)
		}
		if err := q.QueryRowContext(ctx, `SELECT value FROM _run_state_meta WHERE key='store_id'`).Scan(&id); err != nil {
			return err
		}
		if id == "" {
			return errors.New("missing run-state store identity")
		}
		return nil
	})
}
