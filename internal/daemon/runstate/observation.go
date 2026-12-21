package runstate

import (
	"context"
	"database/sql"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// ObserveVisit projects only the current acquisition's terminal preparation.
// Never return sessions, outputs or private execution material to a renderer.
func ObserveVisit(ctx context.Context, tx *sql.Tx, scope executor.ScopeTask, digest string, v daemonproto.RunExpectation) (executor.RunStateVisit, error) {
	var zero executor.RunStateVisit
	if err := checkReadSchema(ctx, tx); err != nil {
		return zero, err
	}
	s, err := load(ctx, tx, v.RunID)
	if err != nil {
		return zero, err
	}
	if s.Context.ScopeID != scope.ScopeID || s.Context.Subject != scope.Subject || s.Context.Workflow.SHA256 != digest || s.Context.ExecutionID != v.ExecutionID || len(s.StageVisits) == 0 {
		return zero, ErrConflict
	}
	if v.Park != nil {
		if _, err = checkParkedSource(s, *v.Park, scope.ScopeID); err != nil {
			return zero, err
		}
	}
	last := s.StageVisits[len(s.StageVisits)-1]
	if last.Attempt != v.Attempt || last.Generation != v.Generation || last.ExecutionID != v.ExecutionID {
		return zero, ErrConflict
	}
	return executor.RunStateVisit{Termination: last.Termination, GrantFingerprint: last.GrantFingerprint}, nil
}
