package adhoclease

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/executor"
)

// WithCompletedWorkspaceResult holds the original effect gate through an
// operator action. The receipt cannot authorize another run or lease effect.
func (a *EffectAttachment) WithCompletedWorkspaceResult(ctx context.Context, source, runID string, remove bool,
	checkHandoff func() error, act func(executor.WorkspaceResultRef) error) (reason string, err error) {
	s := a.store
	reason = "terminal_evidence_unavailable"
	err = s.withGate(ctx, runID, false, func() error {
		var token string
		if err := s.db.QueryRowContext(ctx, `
SELECT lease_token FROM adhoc_grants WHERE run_id=? AND source_root=? ORDER BY attempt DESC LIMIT 1`, runID, source).Scan(&token); err != nil {
			return fmt.Errorf("read original ad hoc grant: %w", err)
		}
		grant, err := s.historicalGrant(ctx, token)
		if err != nil {
			return err
		}
		op, err := s.confirmedWorkspaceTerminal(ctx, grant)
		if err != nil {
			return fmt.Errorf("verify confirmed terminal receipt: %w", err)
		}
		if op.Kind != "complete" {
			return errors.New("result branch removal requires a confirmed completion")
		}
		if err := checkHandoff(); err != nil {
			reason = ""
			return err
		}
		reason = "run_not_settled"
		if err := s.inspectionDiscardReady(ctx, grant, op); err != nil {
			return fmt.Errorf("verify retired grant, settled operations and closed attachments: %w", err)
		}
		drain, err := s.readWorkspaceDrain(ctx, grant, false)
		if err != nil {
			return fmt.Errorf("verify execution drain: %w", err)
		}
		if drain.joined == 0 {
			return errors.New("the run has no durable joined and drained launch")
		}
		reason = "terminal_evidence_unavailable"
		command, err := s.inspectionDiscardCommand(ctx, grant, op)
		if err != nil {
			return fmt.Errorf("verify delivered result: %w", err)
		}
		if command.Result == nil || !command.Result.Success || command.Result.WorkspaceResultRef == nil {
			return errors.New("completion has no successful managed result")
		}
		ref := *command.Result.WorkspaceResultRef
		reason = ""
		if !remove {
			return act(ref)
		}
		return sourceFilesystemEffect(ctx, s.db, func() error { return act(ref) })
	})
	return reason, err
}
