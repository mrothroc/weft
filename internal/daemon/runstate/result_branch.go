package runstate

import (
	"context"
	"database/sql"
	"errors"
)

// HasRangeHandoff reports whether any seal is retained, including one which is
// not ready or reserved for a successor. It does not open a writer or migrate.
func (s *Store) HasRangeHandoff(ctx context.Context, runID string) (bool, error) {
	db, err := sql.Open("sqlite", s.connectionURI("ro"))
	if err != nil {
		return false, err
	}
	defer func() { _ = db.Close() }()
	if err := checkReadSchema(ctx, db); err != nil {
		if !errors.Is(err, ErrNotFound) {
			return false, err
		}
		var orphan bool
		err := retryTransient(ctx, func() error {
			return db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='run_states')").Scan(&orphan)
		})
		if err == nil && orphan {
			err = ErrConflict
		}
		return false, err
	}
	var found bool
	err = retryTransient(ctx, func() error {
		return db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM run_states WHERE run_id=? AND handoff_json IS NOT NULL)", runID).Scan(&found)
	})
	return found, err
}
