package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

type bindingOverride struct {
	Parent         string `json:"parent_operation_id"`
	Actor          string `json:"actor"`
	Reason         string `json:"reason"`
	Justification  string `json:"justification"`
	Classification string `json:"lookup_classification"`
	Record         string `json:"expected_record"`
}

func (s *Store) matchesBindingRecoveryRequest(ctx context.Context, g Grant, row bindingRecoverySnapshot, audit Operation, intent bindingRecoveryIntent, req BindingRecoveryRequest) bool {
	if req.AcceptUnprovenDrain || intent.AcceptUnprovenDrain {
		return req == intent.BindingRecoveryRequest
	}
	if req == intent.BindingRecoveryRequest {
		return true
	}
	if req.AllowUnknown == "" || intent.AllowUnknown != "" {
		return false
	}
	var override bindingOverride
	id := bindingOperationID(s.authorityID, row.ID, "override")
	_, err := s.readConfirmedBindingOperation(ctx, g, id, "reconcile", &override)
	if errors.Is(err, sql.ErrNoRows) {
		return req.ExpectedRecord == row.Digest && audit.ID != ""
	}
	return err == nil && override.Parent == audit.ID && override.Actor == intent.Actor &&
		override.Reason == req.Reason && override.Justification == req.AllowUnknown && override.Record == req.ExpectedRecord
}

func (r *BindingRecovery) AuthorizeUnavailableCancellation(ctx context.Context) error {
	if r.request.AllowUnknown == "" {
		return ErrBindingRemoteUnproven
	}
	s, g := r.store, r.grant
	id := bindingOperationID(s.authorityID, r.binding.ID, "override")
	expected := bindingOverride{Parent: r.audit.ID, Actor: r.intent.Actor, Reason: r.request.Reason,
		Justification: r.request.AllowUnknown, Classification: "historical_lookup_unavailable", Record: r.request.ExpectedRecord}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		var saved bindingOverride
		_, err := s.readConfirmedBindingOperation(ctx, g, id, "reconcile", &saved)
		if err == nil {
			if saved != expected {
				return ErrBindingRecoveryConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return s.write(ctx, func(q *sql.Conn) error {
			if err := r.requireUncertainAudit(ctx, q); err != nil {
				return err
			}
			if r.intent.AllowUnknown == "" {
				row, err := s.bindingSnapshot(ctx, q, r.binding.ID, g.SourceRoot)
				if err != nil {
					return err
				}
				if row.Digest != r.request.ExpectedRecord {
					return ErrBindingRecoveryConflict
				}
			}
			op, err := NewOperation("reconcile", expected)
			if err != nil {
				return err
			}
			op.ID = id
			return s.insertConfirmedBindingOperation(ctx, q, g, op)
		})
	})
}

func (r *BindingRecovery) requireUncertainAudit(ctx context.Context, q rowReader) error {
	if err := verifyOperation(ctx, q, r.grant, r.audit); err != nil {
		return err
	}
	var state string
	if err := q.QueryRowContext(ctx, `SELECT state FROM adhoc_operations WHERE operation_id=?`, r.audit.ID).Scan(&state); err != nil || state != "uncertain" {
		return ErrBindingRecoveryConflict
	}
	return nil
}

func (r *BindingRecovery) Provider() string { return r.binding.PluginOwner }

func (r *BindingRecovery) ReferenceBootstrapForKey(ctx context.Context, audience, keyID string) (daemonproto.AdhocIssuerBootstrap, error) {
	if audience != r.binding.PluginOwner || keyID != "" && keyID != r.keyID {
		return daemonproto.AdhocIssuerBootstrap{}, ErrBindingRecoveryConflict
	}
	return r.store.ReferenceBootstrapForKey(ctx, audience, r.keyID)
}

func (r *BindingRecovery) ReserveScope(ctx context.Context) (scope daemonproto.AdhocEffectScope, issued bool, err error) {
	var raw []byte
	err = r.store.db.QueryRowContext(ctx, `SELECT r.request FROM adhoc_issued_references r JOIN adhoc_operations o USING(operation_id)
WHERE r.binding_id=? AND r.lease_token=? AND o.kind='reserve'`, r.binding.ID, r.grant.Run.Lease.Token).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return scope, false, nil
	}
	if err != nil {
		return scope, false, err
	}
	p, err := daemonproto.DecodeAdhocEffectParams(raw)
	if err != nil {
		return scope, false, err
	}
	if err = r.checkIssued(ctx, p); err != nil {
		return scope, false, err
	}
	return p.Operation.Scope, true, nil
}

func (r *BindingRecovery) checkIssued(ctx context.Context, p daemonproto.AdhocEffectParams) error {
	grant, binding, err := r.store.RecoverTaskEffect(ctx, p)
	if err != nil {
		return err
	}
	if !sameRecoveryGrant(grant, r.grant) || binding != r.binding || p.Reference.Claims.IssuerEpoch != r.epoch || p.Reference.Claims.KeyID != r.keyID {
		return ErrBindingRecoveryConflict
	}
	return nil
}

func (r *BindingRecovery) Pending(ctx context.Context) ([]daemonproto.AdhocEffectParams, error) {
	pending, err := r.store.UnresolvedTaskEffects(ctx, r.grant)
	if err != nil {
		return nil, err
	}
	for _, p := range pending {
		if err := r.checkIssued(ctx, p); err != nil {
			return nil, err
		}
	}
	return pending, nil
}

func (r *BindingRecovery) Acknowledge(ctx context.Context, p daemonproto.AdhocEffectParams, raw json.RawMessage) error {
	if err := r.checkIssued(ctx, p); err != nil {
		return err
	}
	return r.store.ResolveTaskEffect(ctx, r.grant, p, raw)
}

func (r *BindingRecovery) CancelControl(ctx context.Context, p daemonproto.AdhocEffectParams) (daemonproto.AdhocCancelParams, error) {
	if err := r.checkIssued(ctx, p); err != nil {
		return daemonproto.AdhocCancelParams{}, err
	}
	return r.store.CancelTaskEffect(ctx, r.grant, p)
}

func (r *BindingRecovery) AcknowledgeCancellation(ctx context.Context, p daemonproto.AdhocEffectParams, control daemonproto.AdhocCancelParams, raw json.RawMessage) error {
	if err := r.checkIssued(ctx, p); err != nil {
		return err
	}
	return r.store.ResolveTaskCancellation(ctx, r.grant, p, control, raw)
}

func (r *BindingRecovery) GuardAbsent(ctx context.Context) (bool, error) {
	var absent bool
	err := r.store.db.QueryRowContext(ctx, `SELECT b.phase='closed' AND x.guard_absent=1 FROM adhoc_binding_epochs x JOIN adhoc_task_bindings b USING(binding_id)
WHERE b.binding_id=? AND b.lease_token=?`, r.binding.ID, r.grant.Run.Lease.Token).Scan(&absent)
	return absent, err
}

func (r *BindingRecovery) Fence(ctx context.Context) error {
	absent, err := r.GuardAbsent(ctx)
	if err != nil {
		return err
	}
	if !absent && !r.Audited() {
		if err := r.store.CloseTaskIntent(ctx, r.grant, r.binding); err != nil {
			if absent, checkErr := r.GuardAbsent(ctx); checkErr != nil || !absent {
				return err
			}
		}
	}
	return r.store.Fence(ctx, r.grant)
}

// BindingSettlement is the public-safe receipt for closing an unissued task
// binding locally. It proves no provider reservation was ever issued.
type BindingSettlement struct {
	BindingID  string  `json:"binding_id"`
	RunID      string  `json:"run_id"`
	TaskRef    string  `json:"task_ref"`
	Settlement string  `json:"settlement"`
	Receipt    Receipt `json:"receipt"`
}

const bindingSettlementKind = "binding_settlement"

// SettleUnissuedTaskBinding closes a fenced binding only when the host journal
// proves no provider reservation was ever issued: no provider receipt, no
// issued reference, no pending effect and no execution drain. A binding that
// cannot meet that proof is left untouched for audited recovery.
func (s *Store) SettleUnissuedTaskBinding(ctx context.Context, g Grant, b TaskBinding) (*BindingSettlement, error) {
	var result *BindingSettlement
	err := s.withGate(ctx, g.Run.RunID, false, func() error {
		return s.write(ctx, func(q *sql.Conn) error {
			var token, grantState, phase, owner, storeID, taskRef, actor, reservation string
			var absent bool
			err := q.QueryRowContext(ctx, `SELECT b.lease_token,g.state,b.phase,b.plugin_owner,b.plugin_store_id,b.task_ref,b.actor_id,b.reservation_id,x.guard_absent
FROM adhoc_task_bindings b JOIN adhoc_grants g USING(lease_token) JOIN adhoc_binding_epochs x USING(binding_id)
WHERE b.binding_id=?`, b.ID).Scan(&token, &grantState, &phase, &owner, &storeID, &taskRef, &actor, &reservation, &absent)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if token != g.Run.Lease.Token || owner != b.PluginOwner || storeID != b.StoreID || taskRef != g.TaskRef || actor != b.ActorID || reservation != b.ReservationID {
				return ErrConflict
			}
			if !GrantReleased(grantState) {
				return ErrConflict
			}
			if phase == "closed" {
				return nil
			}
			settlement, err := bindingSettlement(ctx, q, b.ID, token)
			if err != nil {
				return err
			}
			if settlement != settlementNeverReserved {
				return nil
			}
			var pending, drains int
			if err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM adhoc_operations WHERE lease_token=? AND state IN ('pending','uncertain')),(SELECT count(*) FROM adhoc_execution_drains WHERE lease_token=?)`, token, token).Scan(&pending, &drains); err != nil {
				return err
			}
			if pending != 0 || drains != 0 {
				return nil
			}
			op, err := NewOperation(bindingSettlementKind, struct {
				BindingID  string `json:"binding_id"`
				Settlement string `json:"settlement"`
			}{b.ID, settlement})
			if err != nil {
				return err
			}
			op.ID = bindingOperationID(s.authorityID, b.ID, bindingSettlementKind)
			if err := s.insertConfirmedBindingOperation(ctx, q, g, op); err != nil {
				return err
			}
			updated, err := q.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase='closed' WHERE binding_id=? AND lease_token=? AND phase<>'closed'`, b.ID, token)
			if err != nil {
				return err
			}
			n, err := updated.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrConflict
			}
			updated, err = q.ExecContext(ctx, `UPDATE adhoc_binding_epochs SET guard_absent=1 WHERE binding_id=? AND NOT EXISTS(SELECT 1 FROM adhoc_issued_references WHERE binding_id=?)`, b.ID, b.ID)
			if err != nil {
				return err
			}
			n, err = updated.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrConflict
			}
			receipt := s.Receipt(g, op)
			result = &BindingSettlement{BindingID: b.ID, RunID: g.Run.RunID, TaskRef: g.TaskRef, Settlement: settlement, Receipt: receipt}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// AbandonUnissued extends the unadmitted-reserve rule to the crash before
// creation of any signed reserve. Both absence checks share the fenced writer.
const settlementNeverReserved = "never-reserved"

// bindingSettlement is evaluated on the fenced acquisition. A provider receipt
// or any issued reference rules out the host-only proof of no reservation.
func bindingSettlement(ctx context.Context, q rowReader, binding, token string) (string, error) {
	var unissued bool
	err := q.QueryRowContext(ctx, `SELECT plugin_receipt IS NULL
AND NOT EXISTS (SELECT 1 FROM adhoc_issued_references WHERE binding_id=?)
FROM adhoc_task_bindings WHERE binding_id=? AND lease_token=?`, binding, binding, token).Scan(&unissued)
	if err != nil || !unissued {
		return "", err
	}
	return settlementNeverReserved, nil
}

func (r *BindingRecovery) AbandonUnissued(ctx context.Context) error {
	s, g := r.store, r.grant
	if err := s.Fence(ctx, g); err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		return s.write(ctx, func(q *sql.Conn) error {
			if err := r.requireUncertainAudit(ctx, q); err != nil {
				return err
			}
			row, err := s.bindingSnapshot(ctx, q, r.binding.ID, g.SourceRoot)
			if err != nil {
				return err
			}
			if row.Token != g.Run.Lease.Token || !GrantReleased(row.GrantState) ||
				len(row.Unresolved) != 1 || row.Unresolved[0] != r.audit.ID {
				return ErrBindingRemoteUnproven
			}
			settlement, err := bindingSettlement(ctx, q, r.binding.ID, g.Run.Lease.Token)
			if err != nil {
				return err
			}
			if settlement != settlementNeverReserved || row.Epoch != r.epoch {
				return ErrBindingRemoteUnproven
			}
			if row.Phase == "closed" && row.GuardAbsent {
				return nil
			}
			result, err := q.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase='closed' WHERE binding_id=? AND lease_token=? AND phase IN ('requested','close_pending')`, r.binding.ID, g.Run.Lease.Token)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil || n != 1 {
				return ErrBindingRemoteUnproven
			}
			_, err = q.ExecContext(ctx, `UPDATE adhoc_binding_epochs SET guard_absent=1 WHERE binding_id=? AND epoch=?`, r.binding.ID, r.epoch)
			return err
		})
	})
}

func (r *BindingRecovery) IssueRelease(ctx context.Context, scope daemonproto.AdhocEffectScope) (p daemonproto.AdhocEffectParams, err error) {
	keys, err := r.ReferenceBootstrapForKey(ctx, scope.Audience, r.keyID)
	if err != nil {
		return p, err
	}
	if r.Audited() {
		version, err := r.store.reserveVersion(ctx, r.binding.ID, r.grant.Run.Lease.Token)
		if err != nil {
			return p, err
		}
		command, err := json.Marshal(daemonproto.AdhocAuditedReleaseCommand{
			Owner:        daemonproto.AdhocReleaseOwner{BindingID: r.binding.ID, ReservationID: r.binding.ReservationID, ActorID: r.binding.ActorID},
			GuardVersion: version, Reason: r.intent.Reason, Operator: r.intent.Actor, Receipt: daemonproto.AdhocAuditReceipt(r.store.Receipt(r.grant, r.audit))})
		if err != nil {
			return p, err
		}
		return r.store.issueTaskEffect(ctx, r.grant, r.binding, TaskEffectRequest{Scope: scope, Kind: daemonproto.AdhocAuditedRelease, Command: command, VerificationKeys: keys.Keys}, r)
	}
	return r.store.issueTaskEffect(ctx, r.grant, r.binding, TaskEffectRequest{Scope: scope, Kind: "release",
		Command: json.RawMessage(`{}`), VerificationKeys: keys.Keys}, r)
}

func (r *BindingRecovery) releaseSlot(ctx context.Context, q rowReader) (string, error) {
	if err := r.requireUncertainAudit(ctx, q); err != nil {
		return "", err
	}
	var priorReceipt bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM adhoc_issued_references ref
JOIN adhoc_operations op USING(operation_id) WHERE ref.binding_id=? AND ref.lease_token=?
AND ref.outcome_kind='receipt' AND op.kind IN ('release','audited_release'))`, r.binding.ID, r.grant.Run.Lease.Token).Scan(&priorReceipt); err != nil {
		return "", err
	}
	if priorReceipt {
		return "", ErrBindingReleaseRefused
	}
	key := r.audit.ID
	for {
		slot := bindingOperationID(r.store.authorityID, r.binding.ID, "release:"+key)
		var outcome string
		err := q.QueryRowContext(ctx, `SELECT COALESCE(outcome_kind,'') FROM adhoc_issued_references
WHERE operation_id=? AND binding_id=? AND epoch=? AND lease_token=?`, slot, r.binding.ID, r.epoch, r.grant.Run.Lease.Token).Scan(&outcome)
		if errors.Is(err, sql.ErrNoRows) {
			return slot, nil
		}
		if err != nil {
			return "", err
		}
		switch outcome {
		case "cancelled":
			key = slot
		case "receipt":
			return "", ErrBindingReleaseRefused
		default:
			return "", ErrBindingRemoteUnproven
		}
	}
}

// sameRecoveryGrant compares grants by identity: the run binding through its
// Equal and the remaining fields by value, never by struct equality.
func sameRecoveryGrant(a, b Grant) bool {
	return a.Run.Equal(b.Run) && a.AuthorityID == b.AuthorityID && a.OwnerID == b.OwnerID &&
		a.SourceRoot == b.SourceRoot && a.TaskRef == b.TaskRef && a.TTL == b.TTL && a.Cadence == b.Cadence
}
