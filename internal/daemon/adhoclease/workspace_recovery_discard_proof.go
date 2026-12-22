package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func (s *Store) inspectionDiscardReady(ctx context.Context, g Grant, op Operation) error {
	return s.checkInspectionDiscardReady(ctx, s.db, g, op)
}

func (s *Store) checkInspectionDiscardReady(ctx context.Context, q rowReader, g Grant, op Operation) error {
	if _, err := s.checkGrant(ctx, q, g, Recovery); err != nil {
		return err
	}
	var active int
	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM adhoc_grants WHERE run_id=? AND state NOT IN "+GrantReleasedStatesSQL(), g.Run.RunID).Scan(&active); err != nil {
		return err
	}
	if active != 0 {
		return ErrConflict
	}
	if err := recoveryReadyExcept(ctx, q, g, op, nil); err != nil {
		return err
	}
	if err := s.unresolvedReferences(ctx, q, g.Run.Lease.Token); err != nil {
		return err
	}
	return workspaceAttachmentsClosed(ctx, q, g)
}

type discardDrainEvidence struct {
	Drained    int `json:"drained"`
	NotStarted int `json:"not_started"`
	Recovered  int `json:"recovered,omitempty"`
	joined     int
}

func (s *Store) inspectionDiscardDrain(ctx context.Context, g Grant, r executor.WorktreeRecord, settled bool) (discardDrainEvidence, error) {
	summary, err := readWorkspaceDrain(ctx, s.db, g, settled)
	if err == nil && summary == (discardDrainEvidence{}) && (r.ExternalEffect == nil || r.ExternalEffect.Status != "unstarted") {
		err = ErrConflict
	}
	if err != nil && !settled {
		// A binding-recovered drain is read as recovered only when settled is
		// true, but settled requires the absence of a terminal report. When a
		// terminal report exists, the same rows refuse here; name that
		// combination instead of the bare conflict.
		if recovered, recErr := readWorkspaceDrain(ctx, s.db, g, true); recErr == nil && recovered.Recovered > 0 {
			return summary, s.discardRefusal(WorkspaceDiscardDrainUnproven, g, r)
		}
	}
	return summary, err
}

func readWorkspaceDrain(ctx context.Context, q workspaceReceiptQuery, g Grant, settled bool) (discardDrainEvidence, error) {
	var summary discardDrainEvidence
	rows, err := q.QueryContext(ctx, `SELECT d.execution_id,d.phase,d.drain_receipt,(`+unresolvedDrainWhere(false)+`)
FROM adhoc_execution_drains d WHERE d.lease_token=?`, g.Run.Lease.Token)
	if err != nil {
		return summary, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, phase string
		var raw []byte
		var unresolved bool
		if err := rows.Scan(&id, &phase, &raw, &unresolved); err != nil {
			return summary, err
		}
		var proof execproc.ProcessEvidence
		if unresolved || id == "" || daemonproto.DecodeClosed(raw, &proof) != nil || proof.Nonce != id {
			return summary, ErrConflict
		}
		if settled && phase == "unknown" && proof.Joined && !proof.NotStarted {
			summary.Recovered++
			continue
		}
		if !processDrainConfirmed(proof) {
			return summary, ErrConflict
		}
		switch {
		case phase == "drained":
			summary.Drained++
			// The native observer also uses this phase for a proven no-start.
			// Only joined launches establish the post-engine discard condition.
			if proof.Joined && proof.DrainKnown && !proof.NotStarted {
				summary.joined++
			}
		case phase == "not_started" && proof.NotStarted:
			summary.NotStarted++
		default:
			return summary, ErrConflict
		}
	}
	if err := rows.Err(); err != nil {
		return summary, err
	}
	return summary, nil
}

func (s *Store) confirmedWorkspaceTerminal(ctx context.Context, q rowReader, g Grant) (Operation, error) {
	var op Operation
	if err := q.QueryRowContext(ctx, `
SELECT o.operation_id,o.kind,o.request_digest,o.payload
FROM adhoc_grants g JOIN adhoc_operations o ON o.operation_id=g.terminal_operation_id AND o.lease_token=g.lease_token
WHERE g.lease_token=? AND o.state='confirmed'`, g.Run.Lease.Token).Scan(&op.ID, &op.Kind, &op.Digest, &op.Payload); errors.Is(err, sql.ErrNoRows) {
		return op, missingWorkspaceTerminal(ctx, q, g)
	} else if err != nil {
		return op, err
	}
	if !terminal(op.Kind) {
		return op, ErrConflict
	}
	_, err := s.readReceipt(ctx, q, g, op)
	return op, err
}

func (s *Store) inspectionDiscardTerminal(ctx context.Context, g Grant, r executor.WorktreeRecord) (Operation, *executor.WorkspaceResultRef, bool, error) {
	op, err := s.confirmedWorkspaceTerminal(ctx, s.db, g)
	if err != nil {
		return op, nil, false, err
	}
	command, err := inspectionDiscardCommand(ctx, s.db, g, op)
	if err != nil {
		return op, nil, false, err
	}
	dirtyResult := false
	switch op.Kind {
	case "escalate":
		event := command.Event
		if event == nil || event.TaskID != r.TaskID || event.Metadata["worktree_path"] != r.RootDir || event.Reason == executor.EscalationReasonGateInvocationBlocked {
			return op, nil, false, ErrConflict
		}
		if _, claimed := event.Metadata["artifact_recovery"]; claimed {
			return op, nil, false, s.discardRefusal(WorkspaceDiscardUseReclaim, g, r)
		}
	case "fail":
		if strings.Contains(command.Message, "\nWEFT_ARTIFACT_RECOVERY_V1:") {
			return op, nil, false, s.discardRefusal(WorkspaceDiscardUseReclaim, g, r)
		}
		dirtyResult = g.TaskRef == "" && g.Run.Placement == "adhoc" && command.Message == executor.WorkspaceResultUncommittedReason
	}
	if command.Result == nil {
		return op, nil, dirtyResult, nil
	}
	ref := command.Result.WorkspaceResultRef
	if ref != nil && (ref.RepositoryCommonDir != r.CommonDir || ref.Branch != "refs/heads/"+r.Branch || ref.BaseCommit != r.BaseCommit) {
		return op, nil, false, ErrConflict
	}
	return op, ref, dirtyResult, nil
}

type workspaceTerminalCommand struct {
	daemonproto.TaskAdhocCommand
	ownerScope *daemonproto.AdhocEffectScope
	actor      string
}

func inspectionDiscardCommand(ctx context.Context, q rowReader, g Grant, op Operation) (workspaceTerminalCommand, error) {
	var command workspaceTerminalCommand
	if g.TaskRef != "" {
		var request, outcome []byte
		if err := q.QueryRowContext(ctx, `
SELECT r.request,r.outcome FROM adhoc_issued_references r
JOIN adhoc_task_bindings b ON b.binding_id=r.binding_id AND b.lease_token=r.lease_token
WHERE r.lease_token=? AND r.operation_id=? AND r.outcome_kind='receipt' AND b.task_ref=? AND b.phase='closed'`, g.Run.Lease.Token, op.ID, g.TaskRef).Scan(&request, &outcome); err != nil {
			return command, err
		}
		issued, err := daemonproto.DecodeAdhocEffectParams(request)
		if err != nil {
			return command, err
		}
		archived, err := EffectJournalOperation(issued)
		if err != nil {
			return command, err
		}
		if archived.ID != op.ID || archived.Kind != op.Kind || archived.Digest != op.Digest {
			return command, ErrConflict
		}
		var archivedReceipt daemonproto.AdhocEffectReceipt
		if err := daemonproto.DecodeClosed(outcome, &archivedReceipt); err != nil {
			return command, err
		}
		result, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Historical: true, Receipt: archivedReceipt})
		if err != nil {
			return command, err
		}
		receipt, err := daemonproto.DecodeAdhocEffectResult(result, issued)
		if err != nil {
			return command, err
		}
		if receipt.Receipt.Phase != "closing" {
			return command, ErrConflict
		}
		command.ownerScope = &issued.Operation.Scope
		command.actor = issued.Operation.ActorID
		command.TaskAdhocCommand, err = daemonproto.DecodeTaskAdhocCommand(issued.Operation.Command)
		return command, err
	}
	var err error
	command.TaskAdhocCommand, err = localTerminalCommand(op)
	return command, err
}

// InspectDirtyWorkspaceDiscard observes eligibility through the original host
// grant. The boolean distinguishes this failure from other recovery routes.
func (a *EffectAttachment) InspectDirtyWorkspaceDiscard(ctx context.Context, record executor.WorktreeRecord) (bool, error) {
	if record.TaskID != "" || (record.RecoveryDisposition != executor.WorktreeInspectionOnly && record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled) {
		return false, nil
	}
	s := a.store
	g, err := historicalGrant(ctx, s.db, record.LeaseToken)
	if err != nil || !inspectionDiscardGrantMatches(g, record) {
		return false, nil
	}
	recognized := false
	err = s.withGate(ctx, g.Run.RunID, false, func() error {
		_, _, dirty, err := s.inspectionDiscardTerminal(ctx, g, record)
		if err != nil || !dirty {
			return nil
		}
		recognized = true
		_, _, err = s.inspectDiscardTarget(ctx, g, Operation{}, record, &discardInspectionIntent{})
		return err
	})
	return recognized, err
}
