package sqlite

import (
	"database/sql"
	"fmt"
)

// requireRowsAffected is the shared guard for the store's
// check-RowsAffected-and-wrap pattern after UPDATE/DELETE statements.
//
// It returns zeroErr — unchanged, so call sites keep full control of the
// sentinel and message text — when the statement affected zero rows, and
// wraps any error from RowsAffected itself as "<errContext>: <err>".
//
// The zero-rows sentinel stays explicit at each call site because the
// mapping is semantic, not mechanical: optimistic-concurrency UPDATEs map
// zero rows to model.ErrConflict, DELETEs map it to model.ErrNotFound, and
// the task queue maps it to lease errors.
func requireRowsAffected(result sql.Result, errContext string, zeroErr error) error {
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s: %w", errContext, err)
	}
	if rowsAffected == 0 {
		return zeroErr
	}
	return nil
}
