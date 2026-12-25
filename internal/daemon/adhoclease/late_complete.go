package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

const completeHandoffKind = "complete_handoff"

type completeHandoff struct {
	Binding, Operation, Digest string
	Veto                       bool
}

// AcquireForDispatch gives only the original invocation a way to relinquish
// settlement. A historical grant cannot reconstruct this callback.
func (s *Store) AcquireForDispatch(ctx context.Context, req GrantRequest) (Grant, func(context.Context, TaskBinding, bool) error, error) {
	g, err := s.Acquire(ctx, req)
	if err != nil {
		return g, nil, err
	}
	return g, func(ctx context.Context, b TaskBinding, veto bool) error {
		return s.withGate(ctx, g.Run.RunID, false, func() error {
			return s.write(ctx, func(q *sql.Conn) error {
				row, err := s.bindingSnapshot(ctx, q, b.ID, g.SourceRoot)
				if err != nil {
					return err
				}
				if row.Token != g.Run.Lease.Token || row.Newer || row.GrantState != "revoking" && row.GrantState != "revoked" {
					return ErrConflict
				}
				h := completeHandoff{Binding: b.ID, Veto: veto}
				if err = q.QueryRowContext(ctx, `SELECT o.operation_id,o.request_digest FROM adhoc_grants g
 JOIN adhoc_operations o ON o.operation_id=g.terminal_operation_id AND o.lease_token=g.lease_token
 JOIN adhoc_issued_references r ON r.operation_id=o.operation_id AND r.lease_token=o.lease_token
 WHERE g.lease_token=? AND r.binding_id=? AND o.kind='complete'`, row.Token, b.ID).Scan(&h.Operation, &h.Digest); err != nil {
					return err
				}
				if _, err = readWorkspaceDrain(ctx, q, g, false); err != nil {
					return err
				}
				op, err := NewOperation(completeHandoffKind, h)
				if err != nil {
					return err
				}
				op.ID = s.handoffID(b.ID, h.Operation)
				return s.insertConfirmedBindingOperation(ctx, q, g, op)
			})
		})
	}, nil
}

func (s *Store) handoffID(binding, id string) string {
	return bindingOperationID(s.authorityID, binding, completeHandoffKind+":"+id)
}

// LateComplete owns only the exact terminal and its ordinary guard release.
type LateComplete struct {
	initial  string
	s        *Store
	g        Grant
	b        TaskBinding
	row      bindingRecoverySnapshot
	complete wire.AdhocEffectParams
	keys     wire.AdhocIssuerBootstrap
}

func (a *EffectAttachment) LateComplete(ctx context.Context, source, run string, attempt uint64) (*LateComplete, error) {
	return a.store.LateComplete(ctx, source, run, attempt)
}

func (s *Store) LateComplete(ctx context.Context, source, run string, attempt uint64) (*LateComplete, error) {
	l := &LateComplete{s: s}
	var terminal string
	err := s.withGate(ctx, run, false, func() error {
		var id string
		if err := s.db.QueryRowContext(ctx, `SELECT b.binding_id,g.terminal_operation_id FROM adhoc_grants g
 JOIN adhoc_task_bindings b USING(lease_token) WHERE g.source_root=? AND g.run_id=? AND g.attempt=?`, source, run, attempt).Scan(&id, &terminal); err != nil {
			return err
		}
		var err error
		l.row, err = s.bindingSnapshot(ctx, s.db, id, source)
		if err != nil {
			return err
		}
		l.g, err = historicalGrant(ctx, s.db, l.row.Token)
		if err != nil {
			return err
		}
		r := l.row
		l.b = TaskBinding{ID: id, ReservationID: r.ReservationID, PluginOwner: r.Owner, StoreID: r.StoreID, ActorID: r.Actor}
		return l.check(ctx, s.db)
	})
	if err != nil {
		return nil, err
	}
	l.initial = l.row.Digest
	l.keys, err = s.ReferenceBootstrapForKey(ctx, l.b.PluginOwner, l.row.KeyID)
	if err != nil {
		return nil, err
	}
	p, _, err := l.effect(ctx, "complete", "closing")
	if err != nil || p.Operation.OperationID != terminal {
		return nil, ErrConflict
	}
	l.complete = p
	reserve, ok, err := l.effect(ctx, "reserve", "reserved")
	if err != nil || !ok || wire.MatchAdhocReservation(reserve.Reference.Claims, p.Reference.Claims) != nil {
		return nil, ErrConflict
	}
	if err = l.checkOwner(ctx); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *LateComplete) checkOwner(ctx context.Context) error {
	op, err := EffectJournalOperation(l.complete)
	if err != nil {
		return err
	}
	var h completeHandoff
	id := l.s.handoffID(l.b.ID, op.ID)
	_, err = l.s.readConfirmedBindingOperation(ctx, l.g, id, completeHandoffKind, &h)
	if errors.Is(err, sql.ErrNoRows) {
		// Only a genuinely absent handoff can fall back to native owner proof.
		var exists bool
		if e := l.s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM adhoc_operations WHERE operation_id=?)", id).Scan(&exists); e != nil || exists {
			return ErrConflict
		}
		obs, e := l.s.proveBindingSettleable(ctx, l.g, l.b.ID, BindingRecoveryRequest{}, nil)
		if e != nil || obs.Proof != proofDispatcherIdentity || len(obs.BindingOnly)+len(obs.Recovered) != 0 {
			return ErrBindingOwnerUnproven
		}
		return nil
	}
	if err != nil || h != (completeHandoff{Binding: l.b.ID, Operation: op.ID, Digest: op.Digest}) {
		return ErrConflict
	}
	return nil
}

func (l *LateComplete) check(ctx context.Context, q bindingRecoveryReader) error {
	r, e := l.s.bindingSnapshot(ctx, q, l.b.ID, l.g.SourceRoot)
	if e != nil {
		return e
	}
	if r.Digest != l.row.Digest || r.Newer || r.Token != l.g.Run.Lease.Token ||
		r.Run != l.g.Run.RunID || r.Attempt != l.g.Run.Attempt || r.Generation != l.g.Run.Lease.Generation || r.Task != l.g.TaskRef ||
		r.GuardAbsent != (r.Phase == "closed") {
		return ErrConflict
	}
	_, _, audit, e := l.s.bindingAudit(ctx, q, r)
	if e != nil || audit != "" {
		return ErrConflict
	}
	gen, e := strconv.ParseUint(r.Generation, 10, 64)
	if e != nil {
		return e
	}
	switch r.GrantState {
	case "revoked":
		gen++
	case "revoking":
	default:
		return ErrConflict
	}
	if l.complete.Operation.OperationID != "" {
		var id string
		if err := q.QueryRowContext(ctx, "SELECT terminal_operation_id FROM adhoc_grants WHERE lease_token=?", r.Token).Scan(&id); err != nil || id != l.complete.Operation.OperationID {
			return ErrConflict
		}
	}
	if r.CurrentGeneration != strconv.FormatUint(gen, 10) {
		return ErrConflict
	}
	if _, e = readWorkspaceDrain(ctx, q, l.g, false); e != nil {
		return e
	}
	return nil
}

// effect validates both digest domains and any durable acknowledgment.
// A refused receipt can be journaled as confirmed but never proves success.
func (l *LateComplete) effect(ctx context.Context, kind, phase string) (wire.AdhocEffectParams, bool, error) {
	var p wire.AdhocEffectParams
	var raw, out []byte
	var state, outcome string
	var count int
	err := l.s.db.QueryRowContext(ctx, `SELECT r.request,r.outcome,COALESCE(r.outcome_kind,''),o.state,count(*) OVER()
 FROM adhoc_issued_references r JOIN adhoc_operations o USING(operation_id,lease_token)
 WHERE r.binding_id=? AND r.lease_token=? AND r.epoch=? AND o.kind=?`, l.b.ID, l.row.Token, l.row.Epoch, kind).Scan(&raw, &out, &outcome, &state, &count)
	if err != nil {
		return p, false, err
	}
	if count != 1 {
		return p, false, ErrConflict
	}
	p, err = wire.DecodeAdhocEffectParams(raw)
	if err != nil {
		return p, false, err
	}
	g, b, err := l.s.RecoverTaskEffect(ctx, p)
	if err != nil || !sameRecoveryGrant(g, l.g) || b != l.b || p.Operation.Kind != kind || p.Reference.Claims.IssuerEpoch != l.row.Epoch || p.Reference.Claims.KeyID != l.row.KeyID {
		return p, false, ErrConflict
	}
	o := p.Operation
	if o.Scope.SourceRoot != g.SourceRoot || o.Scope.StoreID != b.StoreID || o.Scope.TaskRef != g.TaskRef || o.Scope.Audience != b.PluginOwner ||
		o.ActorID != b.ActorID || o.ReservationID != b.ReservationID || o.ExecutionID != g.OwnerID ||
		o.Run.RunID != g.Run.RunID || o.Run.Attempt != g.Run.Attempt || !o.Run.DispatchedAt.Equal(g.Run.DispatchedAt) ||
		o.Run.Placement != g.Run.Placement || o.Run.PredecessorRunID != g.Run.PredecessorRunID {
		return p, false, ErrConflict
	}
	fp, err := wire.AdhocLeaseFingerprint(g.AuthorityID, g.Run.Lease.Token, g.Run.Lease.Generation)
	if err != nil {
		return p, false, err
	}
	if _, err = wire.AuthenticateAdhocEffectReference(p, wire.AdhocEffectTrust{Keys: l.keys.Keys, Scope: o.Scope, LeaseFingerprint: fp, LeaseGeneration: g.Run.Lease.Generation}); err != nil {
		return p, false, err
	}
	op, err := EffectJournalOperation(p)
	if err != nil {
		return p, false, err
	}
	if err = verifyOperation(ctx, l.s.db, g, op); err != nil {
		return p, false, err
	}
	if state == "uncertain" && out == nil && outcome == "" {
		return p, false, nil
	}
	if outcome != "receipt" || state != "confirmed" {
		return p, false, ErrConflict
	}
	if _, err = l.s.ReadReceipt(ctx, g, op); err != nil {
		return p, false, err
	}
	receipt, err := archivedEffectReceipt(p, out)
	if err != nil || receipt.Phase != phase {
		return p, false, ErrConflict
	}
	return p, true, nil
}

func (l *LateComplete) Scope() wire.AdhocEffectScope { return l.complete.Operation.Scope }
func (l *LateComplete) BindingID() string            { return l.b.ID }
func (l *LateComplete) ReferenceBootstrapForKey(ctx context.Context, owner, key string) (wire.AdhocIssuerBootstrap, error) {
	if owner != l.b.PluginOwner || key != "" && key != l.row.KeyID {
		return wire.AdhocIssuerBootstrap{}, ErrConflict
	}
	return l.s.ReferenceBootstrapForKey(ctx, owner, l.row.KeyID)
}

func (l *LateComplete) validateResult(ctx context.Context) error {
	cmd, err := wire.DecodeAdhocOperationCommand(l.complete.Operation)
	if err != nil || cmd.Result == nil || !cmd.Result.Success {
		return ErrConflict
	}
	ref := cmd.Result.WorkspaceResultRef
	if err = executor.ValidateManagedStartResult(ctx, l.g.SourceRoot, ref); err != nil {
		return err
	}
	return executor.ValidateWorkspaceResultRef(ctx, ref)
}

func (l *LateComplete) Progressed() bool { return l.initial != l.row.Digest }

// Retained returns current recovery instructions after partial settlement.
func (l *LateComplete) Retained(ctx context.Context) (*BindingRecoveryEntry, error) {
	return l.s.RetainedBinding(ctx, l.g.SourceRoot, l.b.ID)
}

func (l *LateComplete) Closed() bool { return l.row.GuardAbsent }

// Settle accepts only recorded success. Inspection failures never authorize
// cancellation or resubmission of the terminal operation.
func (l *LateComplete) Settle(ctx context.Context, call func(context.Context, string, json.RawMessage) (json.RawMessage, error)) error {
	if err := l.validateResult(ctx); err != nil {
		return err
	}
	release, done, err := l.effect(ctx, "release", "closed")
	fresh := errors.Is(err, sql.ErrNoRows)
	if !fresh && (err != nil || wire.MatchAdhocReservation(l.complete.Reference.Claims, release.Reference.Claims) != nil) {
		return ErrConflict
	}
	if done != l.Closed() {
		return ErrConflict
	}
	if !done {
		if call == nil {
			return ErrConflict
		}
		if len(l.row.Unresolved) > 1 || len(l.row.Unresolved) == 1 && l.row.Unresolved[0] != l.complete.Operation.OperationID && l.row.Unresolved[0] != release.Operation.OperationID {
			return ErrConflict
		}
		if err = l.accept(ctx, call, l.complete, wire.MethodTaskAdhocInspect, "closing", fresh); err != nil {
			return err
		}
		method := wire.MethodTaskAdhocInspect
		if fresh {
			if err = l.checkOwner(ctx); err != nil {
				return err
			}
			release, err = l.s.IssueTaskEffect(ctx, l.g, l.b, TaskEffectRequest{
				Scope: l.Scope(), Kind: "release", Command: json.RawMessage(`{}`),
				OperationID:      bindingOperationID(l.s.authorityID, l.b.ID, "late:"+l.complete.Operation.OperationID),
				VerificationKeys: l.keys.Keys, late: l,
			})
			if err != nil {
				return err
			}
			if err = l.check(ctx, l.s.db); err != nil {
				return err
			}
			method = wire.MethodTaskAdhocRelease
		}
		if err = l.accept(ctx, call, release, method, "closed", false); err != nil {
			return err
		}
	}
	if !l.Closed() || l.row.GrantState != "revoked" || len(l.row.Unresolved) != 0 {
		return ErrConflict
	}
	if _, ok, e := l.effect(ctx, "complete", "closing"); e != nil || !ok {
		return ErrConflict
	}
	if _, ok, e := l.effect(ctx, "release", "closed"); e != nil || !ok {
		return ErrConflict
	}
	if err = l.validateResult(ctx); err != nil {
		return err
	}
	return l.s.withGate(ctx, l.g.Run.RunID, false, func() error {
		return l.check(ctx, l.s.db)
	})
}

func (l *LateComplete) accept(ctx context.Context, call func(context.Context, string, json.RawMessage) (json.RawMessage, error), p wire.AdhocEffectParams, method, phase string, retire bool) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	raw, err = call(ctx, method, raw)
	if err != nil {
		return err
	}
	result, err := wire.DecodeAdhocEffectResult(raw, p)
	if err != nil || result.Receipt.Phase != phase || method == wire.MethodTaskAdhocInspect && !result.Historical {
		return ErrConflict
	}
	if err = l.checkOwner(ctx); err != nil {
		return err
	}
	return l.s.withGate(ctx, l.g.Run.RunID, false, func() error {
		return l.s.write(ctx, func(q *sql.Conn) error {
			if e := l.check(ctx, q); e != nil {
				return e
			}
			if e := l.s.recordTaskReceipt(ctx, q, l.g, p, result); e != nil {
				return e
			}
			if retire {
				if e := l.s.retireGrant(ctx, q, l.g); e != nil {
					return e
				}
			}
			l.row, err = l.s.bindingSnapshot(ctx, q, l.b.ID, l.g.SourceRoot)
			return err
		})
	})
}

func archivedEffectReceipt(p wire.AdhocEffectParams, out []byte) (wire.AdhocEffectReceipt, error) {
	var receipt wire.AdhocEffectReceipt
	if err := wire.DecodeClosed(out, &receipt); err != nil {
		return receipt, err
	}
	result, err := json.Marshal(wire.AdhocEffectResult{Version: 2, Historical: true, Receipt: receipt})
	if err != nil {
		return receipt, err
	}
	_, err = wire.DecodeAdhocEffectResult(result, p)
	return receipt, err
}
