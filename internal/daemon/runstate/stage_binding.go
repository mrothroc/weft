package runstate

import (
	"context"
	"database/sql"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// ReadStageBinding never initializes a database. The store path is attachment-owned.
func (s *Store) ReadStageBinding(ctx context.Context, b executor.ArtifactBinding) (executor.RunState, error) {
	return s.read(ctx, b.RunID)
}

// ReadStageBindingIn reuses the owning row decoder with the host issuer's
// already-open transaction; it opens no path and introduces no second reader.
func ReadStageBindingIn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, b executor.ArtifactBinding) (executor.RunState, error) {
	return load(ctx, q, b.RunID)
}

// ValidateStageBinding requires the exact admitted invocation, not a claimed label.
func ValidateStageBinding(state executor.RunState, r executor.ArtifactRequest, parent string, run executor.RunBinding, execution string) error {
	return daemonproto.ValidateAdhocStageState(state, r, parent, run, execution)
}
