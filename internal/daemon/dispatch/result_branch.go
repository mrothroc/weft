package dispatch

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/runstate"
)

// ResultBranchForRun composes the two readers of completed-run evidence with
// the Git operation, while the original grant's effect gate remains held.
func ResultBranchForRun(ctx context.Context, authority *adhoclease.EffectAttachment, source, base, runID string, req executor.ResultBranchRequest) (executor.ResultBranchReport, error) {
	report := executor.ResultBranchReport{Target: req.Target}
	reason, err := authority.WithCompletedWorkspaceResult(ctx, source, runID, req.Remove, func() error {
		found, err := runstate.New(authority.Locator()).HasRangeHandoff(ctx, runID)
		if err != nil {
			report.Refusal = "range_evidence_unavailable"
			return fmt.Errorf("check the run's range handoff: %w", err)
		}
		if found {
			report.Refusal = "range_handoff_retained"
			return errors.New("the run has a stage-range handoff that requires the exact lease ref; keep the branch")
		}
		return nil
	}, func(ref executor.WorkspaceResultRef) error {
		var err error
		report, err = executor.InspectOrRemoveResultBranch(ctx, source, base, ref, req)
		return err
	})
	if err != nil && report.Refusal == "" {
		report.Refusal = reason
		if report.Refusal == "" {
			report.Refusal = "result_branch_authority_unavailable"
		}
	}
	return report, err
}
