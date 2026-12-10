package sqlite

import (
	"context"
	"database/sql"
	"errors"
)

// leaseCommitError preserves cancellation when rollback won the commit race.
func leaseCommitError(ctx context.Context, err error) error {
	if errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	return err
}
