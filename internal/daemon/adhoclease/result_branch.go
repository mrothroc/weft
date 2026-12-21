package adhoclease

import (
	"context"
	"database/sql"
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
		var evidence LandResultEvidence
		var err error
		evidence, reason, err = s.completedWorkspaceResult(ctx, s.db, source, runID, 0, checkHandoff)
		if err != nil {
			return err
		}
		if !remove {
			return act(evidence.Ref)
		}
		return sourceFilesystemEffect(ctx, s.db, func() error { return act(evidence.Ref) })
	})
	return reason, err
}

type workspaceReceiptQuery interface {
	rowReader
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) completedWorkspaceResult(ctx context.Context, q workspaceReceiptQuery, source, runID string, attempt int,
	checkHandoff func() error) (LandResultEvidence, string, error) {
	return s.settledWorkspaceResult(ctx, q, source, runID, attempt, checkHandoff, nil)
}

func (s *Store) settledWorkspaceResult(ctx context.Context, q workspaceReceiptQuery, source, runID string, attempt int, checkHandoff func() error, stop *executor.WorkspaceResultRef) (LandResultEvidence, string, error) {
	const unavailable = "terminal_evidence_unavailable"
	const unsettled = "run_not_settled"
	var evidence LandResultEvidence
	var token string
	if err := q.QueryRowContext(ctx, `
SELECT lease_token FROM adhoc_grants WHERE run_id=? AND source_root=? AND (?=0 OR attempt=?)
ORDER BY attempt DESC LIMIT 1`, runID, source, attempt, attempt).Scan(&token); err != nil {
		return evidence, unavailable, fmt.Errorf("read original ad hoc grant: %w", err)
	}
	grant, err := historicalGrant(ctx, q, token)
	if err != nil {
		return evidence, unavailable, err
	}
	op, err := s.confirmedWorkspaceTerminal(ctx, q, grant)
	if err != nil {
		return evidence, unavailable, fmt.Errorf("verify confirmed terminal finalizer receipt: %w", err)
	}
	if stop != nil && op.Kind != "escalate" {
		return evidence, unavailable, errors.New("expected a confirmed review stop")
	}
	if stop == nil && op.Kind != "complete" {
		return evidence, unavailable, errors.New("result requires a confirmed completion")
	}
	if checkHandoff != nil {
		if err := checkHandoff(); err != nil {
			return evidence, "", err
		}
	}
	if err := s.checkInspectionDiscardReady(ctx, q, grant, op); err != nil {
		return evidence, unsettled, fmt.Errorf("verify retired grant, settled operations and closed attachments: %w", err)
	}
	drain, err := readWorkspaceDrain(ctx, q, grant, false)
	if err != nil {
		return evidence, unsettled, fmt.Errorf("verify execution drain: %w", err)
	}
	if drain.joined == 0 {
		return evidence, unsettled, errors.New("the run has no durable joined and drained launch")
	}
	command, err := inspectionDiscardCommand(ctx, q, grant, op)
	if err != nil {
		return evidence, unavailable, fmt.Errorf("verify delivered result: %w", err)
	}
	if stop != nil {
		e := command.Event
		if grant.TaskRef == "" || command.ownerScope == nil || e == nil || e.TaskID != grant.TaskRef || e.Reason != executor.EscalationReasonHumanReviewRequest || e.Metadata["lease_branch"] != stop.Branch || e.Metadata["lease_head"] != stop.HeadCommit || stop.HeadCommit == "" || stop.HeadCommit == stop.BaseCommit || command.Result != nil {
			return evidence, unavailable, errors.New("review stop does not match the retained delivery")
		}
		if _, recovery := e.Metadata["artifact_recovery"]; recovery {
			return evidence, unavailable, ErrConflict
		}
		return LandResultEvidence{RunID: grant.Run.RunID, Attempt: grant.Run.Attempt, OperationID: op.ID, OwnerScope: command.ownerScope, Actor: command.actor, Binding: grant.Binding(), Ref: *stop, ReviewGate: e.Metadata["gate_name"]}, "", nil
	}
	if command.Result == nil || !command.Result.Success || command.Result.WorkspaceResultRef == nil {
		return evidence, unavailable, errors.New("completion has no successful managed result")
	}
	return LandResultEvidence{
		RunID: grant.Run.RunID, Attempt: grant.Run.Attempt, OperationID: op.ID,
		OwnerScope: command.ownerScope, Actor: command.actor, Binding: grant.Binding(), Ref: *command.Result.WorkspaceResultRef,
		GateResults: command.Result.GateResults,
	}, "", nil
}
