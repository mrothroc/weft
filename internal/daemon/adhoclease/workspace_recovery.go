package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

var ErrInspectionOnlyWorkspace = errors.New("inspection-only: use weft workspace recovery-discard for eligible ad hoc workspaces")

// ErrNoWorkspaceTerminal identifies an acquisition with no terminal operation.
var ErrNoWorkspaceTerminal = errors.New("no confirmed terminal report is recorded for this workspace's run")

// missingWorkspaceTerminal distinguishes absence from an unconfirmed terminal
// operation or a terminal pointer whose operation cannot be loaded.
func missingWorkspaceTerminal(ctx context.Context, q rowReader, g Grant) error {
	var absent bool
	err := q.QueryRowContext(ctx, `SELECT g.terminal_operation_id IS NULL AND NOT EXISTS (
 SELECT 1 FROM adhoc_operations o WHERE o.lease_token=g.lease_token AND o.kind IN ('complete','fail','escalate')
)
FROM adhoc_grants g WHERE g.lease_token=?`, g.Run.Lease.Token).Scan(&absent)
	if err != nil {
		return err
	}
	if !absent {
		return ErrConflict
	}
	return ErrNoWorkspaceTerminal
}

// settledBindingDisposition verifies a missing terminal report can be replaced
// by the confirmed binding recovery audit for workspace removal. The caller
// holds the run gate. The census observation can commit before that audit.
func (s *Store) settledBindingDisposition(ctx context.Context, g Grant, removal Operation) (string, error) {
	if err := missingWorkspaceTerminal(ctx, s.db, g); err != ErrNoWorkspaceTerminal {
		return "", err
	}
	if g.TaskRef == "" {
		return "", ErrNoWorkspaceTerminal
	}
	if err := s.inspectionDiscardReady(ctx, g, removal); err != nil {
		return "", err
	}
	row := bindingRecoverySnapshot{Token: g.Run.Lease.Token, Source: g.SourceRoot}
	row.Generation = g.Run.Lease.Generation
	err := s.db.QueryRowContext(ctx, `
SELECT b.binding_id,x.epoch
FROM adhoc_task_bindings b JOIN adhoc_binding_epochs x USING(binding_id)
WHERE b.lease_token=? AND b.task_ref=? AND b.phase='closed' AND x.guard_absent=1
 AND (SELECT count(*) FROM adhoc_task_bindings WHERE lease_token=b.lease_token)=1`,
		row.Token, g.TaskRef).Scan(&row.ID, &row.Epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoWorkspaceTerminal
	}
	if err != nil {
		return "", err
	}
	audit, _, state, err := s.bindingAudit(ctx, s.db, row)
	if err != nil {
		return "", err
	}
	if state != "confirmed" {
		return "", ErrNoWorkspaceTerminal
	}
	if _, err := s.ReadReceipt(ctx, g, audit); err != nil {
		return "", err
	}
	var unresolved bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM adhoc_execution_drains d JOIN adhoc_grants g USING(lease_token) WHERE g.run_id=? AND `+
		unresolvedDrainWhere(false)+`)`, g.Run.RunID).Scan(&unresolved); err != nil {
		return "", err
	}
	if unresolved {
		return "", ErrConflict
	}
	return audit.ID, nil
}

// recoveryWorkspaceGrant reads this context's historical capability only. Its
// presence grants nothing: check(Recovery), recoveryReady and the native gate
// still decide whether a physical recovery effect can occur.
func (s *Store) recoveryWorkspaceGrant(ctx context.Context, r executor.WorktreeRecord) (Grant, *executor.ArtifactRecovery, error) {
	g, err := historicalGrant(ctx, s.db, r.LeaseToken)
	if err != nil {
		return g, nil, err
	}
	if g.Run.Lease.Generation != r.LeaseGeneration || g.Run.RunID != r.RunID || g.SourceRoot != r.SourceRoot || g.TaskRef != r.TaskID {
		return g, nil, ErrConflict
	}
	var operation Operation
	if err := s.db.QueryRowContext(ctx, `SELECT operation_id,kind,request_digest,payload FROM adhoc_operations WHERE lease_token=? AND kind IN ('fail','escalate') AND state='confirmed'`, r.LeaseToken).Scan(&operation.ID, &operation.Kind, &operation.Digest, &operation.Payload); errors.Is(err, sql.ErrNoRows) {
		return g, nil, missingWorkspaceTerminal(ctx, s.db, g)
	} else if err != nil {
		return g, nil, err
	}
	if _, err := s.ReadReceipt(ctx, g, operation); err != nil {
		return g, nil, err
	}
	var command daemonproto.TaskAdhocCommand
	issued, referenceErr := s.ReadIssuedTaskEffect(ctx, g, operation.ID)
	switch {
	case referenceErr == nil:
		command, err = daemonproto.DecodeTaskAdhocCommand(issued.Operation.Command)
	case errors.Is(referenceErr, sql.ErrNoRows):
		command, err = localTerminalCommand(operation)
	default:
		err = referenceErr
	}
	if err != nil {
		return g, nil, err
	}
	p := executor.TerminalPayload{Kind: executor.TerminalReportKind(operation.Kind), Reason: command.Message}
	if command.Event != nil {
		p.Event = *command.Event
	}
	d := executor.ArtifactRecoveryFromTerminal(p)
	if d == nil || d.RunID != r.RunID || d.WorkspaceID != r.WorkspaceID || d.WorkspaceRoot != r.RootDir {
		return g, nil, ErrConflict
	}
	return g, d, nil
}

type workspaceRecoveryDisposition struct {
	artifact       *executor.ArtifactRecovery
	bindingAuditID string
}

func (s *Store) inspectWorkspaceRecovery(ctx context.Context, r executor.WorktreeRecord) (Grant, workspaceRecoveryDisposition, error) {
	var disposition workspaceRecoveryDisposition
	if r.RecoveryDisposition == executor.WorktreeInspectionOnly {
		return Grant{}, disposition, ErrInspectionOnlyWorkspace
	}
	if r.RecoveryDisposition != executor.WorktreeRecoveryUnsettled || r.State != "ready" {
		return Grant{}, disposition, ErrConflict
	}
	g, artifact, terminalErr := s.recoveryWorkspaceGrant(ctx, r)
	if terminalErr != nil && terminalErr != ErrNoWorkspaceTerminal {
		return g, disposition, terminalErr
	}
	disposition.artifact = artifact
	err := s.withGate(ctx, g.Run.RunID, false, func() error {
		if terminalErr == ErrNoWorkspaceTerminal {
			auditID, err := s.settledBindingDisposition(ctx, g, Operation{})
			if err != nil {
				return err
			}
			disposition.bindingAuditID = auditID
			_, err = executor.InspectManagedWorktreeSettledDiscard(ctx, r)
			return err
		}
		if err := s.check(ctx, g, Recovery); err != nil {
			return err
		}
		if err := s.recoveryReady(ctx, g, Operation{}); err != nil {
			return err
		}
		return workspaceAttachmentsClosed(ctx, s.db, g)
	})
	return g, disposition, s.classifyRemovalUnresolved(ctx, g, r, "", err)
}

// Discarding files cannot clear an outstanding plugin reservation. These are
// native attachment facts; no plugin table or lifecycle is read or changed.
func workspaceAttachmentsClosed(ctx context.Context, q rowReader, g Grant) error {
	var pending int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_task_bindings WHERE lease_token=? AND phase<>'closed'`, g.Run.Lease.Token).Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return ErrConflict
	}
	return nil
}

// InspectWorkspaceRecovery is operator readback through the original authority.
// A descriptor may accompany an error: the material is known but not releasable.
func (a *EffectAttachment) InspectWorkspaceRecovery(ctx context.Context, r executor.WorktreeRecord) (*executor.ArtifactRecovery, error) {
	_, disposition, err := a.store.inspectWorkspaceRecovery(ctx, r)
	return disposition.artifact, err
}

// ReclaimWorkspace discards exactly one held ad hoc root under the SAME native
// effect gate as grant execution and retirement. It never revives the old grant,
// reports an outcome, changes a disposition or mutates another context's store.
func (a *EffectAttachment) ReclaimWorkspace(ctx context.Context, base string, r executor.WorktreeRecord, expected string) error {
	if r.RecoveryDisposition == executor.WorktreeInspectionOnly {
		return ErrInspectionOnlyWorkspace
	}
	if expected == "" || expected != executor.ManagedWorktreeRecordDigest(r) {
		return ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	g, disposition, err := a.store.inspectWorkspaceRecovery(ctx, r)
	if err != nil {
		return err
	}
	// Reuse the native recovery-operation journal and admission path. A crash
	// beyond this boundary is uncertain and cannot silently repeat deletion.
	intent := map[string]string{"action": "discard_workspace", "workspace_id": r.WorkspaceID, "record_digest": expected}
	if disposition.bindingAuditID != "" {
		intent["binding_recovery_operation_id"] = disposition.bindingAuditID
	}
	op, err := NewOperation("reconcile", intent)
	if err != nil {
		return err
	}
	if err := a.store.RecordIntent(ctx, g, op, Recovery); err != nil {
		return err
	}
	err = a.store.WithGrantEffect(ctx, g, op, Recovery, func() error {
		var refs []*executor.WorkspaceResultRef
		if disposition.bindingAuditID != "" {
			auditID, err := a.store.settledBindingDisposition(ctx, g, op)
			if err != nil {
				return err
			}
			if auditID != disposition.bindingAuditID {
				return ErrConflict
			}
			ref, err := executor.InspectManagedWorktreeSettledDiscard(ctx, r)
			if err != nil {
				return err
			}
			refs = append(refs, ref)
		} else if err := workspaceAttachmentsClosed(ctx, a.store.db, g); err != nil {
			return err
		}
		remove := func() error {
			if err := executor.RemoveManagedWorktreeTree(ctx, base, r, refs...); err != nil {
				return err
			}
			return executor.FinalizeManagedWorktree(ctx, base, r)
		}
		if disposition.bindingAuditID != "" {
			return sourceFilesystemEffect(ctx, a.store.db, remove)
		}
		return remove()
	})
	if err != nil {
		return err
	}
	return a.store.Confirm(ctx, g, op, a.store.Receipt(g, op))
}

func historicalGrant(ctx context.Context, q rowReader, token string) (Grant, error) {
	var g Grant
	var dispatched string
	var ttl, cadence int64
	err := q.QueryRowContext(ctx, `SELECT g.authority_id,g.owner_id,g.run_id,g.attempt,g.generation,g.source_root,COALESCE(g.task_ref,''),g.ttl_ns,g.cadence_ns,a.dispatched_at,COALESCE(a.predecessor_run_id,'') FROM adhoc_grants g JOIN dispatch_admissions a USING(run_id) WHERE g.lease_token=? AND a.placement='adhoc'`, token).Scan(&g.AuthorityID, &g.OwnerID, &g.Run.RunID, &g.Run.Attempt, &g.Run.Lease.Generation, &g.SourceRoot, &g.TaskRef, &ttl, &cadence, &dispatched, &g.Run.PredecessorRunID)
	if err != nil {
		return g, errors.Join(ErrConflict, err)
	}
	g.Run.Lease.Token = token
	g.Run.Placement = "adhoc"
	g.TTL = time.Duration(ttl)
	g.Cadence = time.Duration(cadence)
	g.Run.DispatchedAt, err = timefmt.Parse(dispatched)
	if err != nil {
		return g, err
	}

	return g, nil
}
