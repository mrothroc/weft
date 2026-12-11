package adhoclease

import (
	"context"

	"wefthq.dev/weft/core/executor"
)

// InspectWorkspaceDiscardForTest runs the production preflight under the run
// gate without creating a discard intent or removing the test worktree.
func InspectWorkspaceDiscardForTest(ctx context.Context, a *EffectAttachment, record executor.WorktreeRecord) error {
	s := a.store
	g, err := historicalGrant(ctx, s.db, record.LeaseToken)
	if err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		_, _, err := s.inspectDiscardTarget(ctx, g, Operation{}, record, &discardInspectionIntent{})
		return err
	})
}
