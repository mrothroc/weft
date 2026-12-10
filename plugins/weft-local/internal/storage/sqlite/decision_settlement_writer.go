package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func (t *txStore) settlementAuthority(ctx context.Context, p daemonproto.DispatchLifecycleReadParams) (h dispatchHead, c decisionClaim, err error) {
	// The lifecycle owner serializes the writer and checks the complete binding
	// and current epoch before any historical evidence is consulted.
	h, err = dispatchCurrent(ctx, t, p)
	if err != nil {
		var reason interface{ Reason() string }
		if errors.As(err, &reason) && reason.Reason() == daemonproto.ErrorKindLifecycleNamespace {
			return h, c, lifecycleRefusal(daemonproto.ErrorKindLifecycleNamespace)
		}
		return h, c, err
	}
	if p.Binding.RepoRoot != t.projectRoot {
		return h, c, lifecycleRefusal(daemonproto.ErrorKindLifecycleNamespace)
	}
	c, err = t.decisionBinding(ctx, p.Binding)
	if err != nil {
		return h, c, err
	}
	if c.preparation == "" || c.binding == nil || c.namespace != p.ExpectedProviderNamespace || c.root != t.projectRoot {
		return h, c, decisionConflict()
	}
	return h, c, nil
}
func (t *txStore) settlementAcceptance(ctx context.Context, h dispatchHead, c decisionClaim) (out daemonproto.DispatchLifecycleReceipt, err error) {
	if h.phase != "accepted" || c.state != "accepted" && c.state != "settled" {
		return out, decisionConflict()
	}
	receipts, err := dispatchReceipts(ctx, t.tx, h.binding)
	if err != nil {
		return out, err
	}
	for _, r := range receipts {
		if r.Kind != "acceptance" {
			continue
		}
		digest, e := daemonproto.DispatchAcceptanceDigest(h.binding, r.RequestDigest)
		if e != nil {
			return out, e
		}
		if r.Binding != h.binding || r.CommandDigest != digest || r.RunAdmission == nil || r.RunAdmission.RunID != h.binding.RunID {
			return out, decisionConflict()
		}
		return r, nil
	}
	return out, decisionConflict()
}
func settlementMatchesAcceptance(c daemonproto.DispatchSettlementCommand, a daemonproto.DispatchLifecycleReceipt) bool {
	return c.AcceptanceEffectID == a.EffectID && c.AcceptanceCommandDigest == a.CommandDigest
}
func (t *txStore) decisionSettlementReceipts(ctx context.Context, b daemonproto.DispatchLifecycleBinding) (out []daemonproto.DispatchSettlementReceipt, err error) {
	out = []daemonproto.DispatchSettlementReceipt{}
	rows, err := t.tx.QueryContext(ctx, `SELECT receipt FROM decision_settlement_receipts WHERE authority_id=? AND scope=? AND admission_key=? AND run_id=? ORDER BY effect_id`, b.AuthorityID, b.Scope, b.ProviderAdmissionKey, b.RunID)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return out, err
		}
		r, e := daemonproto.DecodeDispatchSettlementReceipt(raw)
		if e != nil {
			return out, e
		}
		if r.Binding != b {
			return out, decisionConflict()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (t *txStore) applyDecisionSettlement(ctx context.Context, p daemonproto.DispatchSettlementApplyParams) (out daemonproto.DispatchSettlementReceipt, err error) {
	h, c, err := t.settlementAuthority(ctx, daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: p.Binding, Handle: p.Handle, ExpectedProviderNamespace: p.ExpectedProviderNamespace})
	if err != nil {
		return out, err
	}
	acceptance, err := t.settlementAcceptance(ctx, h, c)
	if err != nil {
		return out, err
	}
	if !settlementMatchesAcceptance(p.Command, acceptance) || p.Command.EscalationRevision != c.revision {
		return out, decisionConflict()
	}
	prior, err := t.decisionSettlementReceipts(ctx, p.Binding)
	if err != nil {
		return out, err
	}
	if len(prior) > 0 {
		if len(prior) != 1 || c.state != "settled" || prior[0].EffectID != p.EffectID || prior[0].CommandDigest != p.CommandDigest || prior[0].Command != p.Command {
			return out, decisionConflict()
		}
		return prior[0], nil
	}
	if c.state != "accepted" {
		return out, decisionConflict()
	}
	var collision int
	if err = t.tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM decision_settlement_receipts WHERE effect_id=?)+(SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_id=?)`, p.EffectID, p.EffectID).Scan(&collision); err != nil {
		return out, err
	}
	if collision != 0 {
		return out, decisionConflict()
	}
	record, err := t.ReadTaskDecision(ctx, c.decision)
	if errors.Is(err, sql.ErrNoRows) {
		return out, decisionConflict()
	}
	if err != nil {
		return out, err
	}
	d := record.Decision
	if record.ProviderNamespace != c.namespace || record.RepoRoot != c.root || d.EntityRef != c.task || d.Revision != c.revision || d.ResolvedAt != nil {
		return out, decisionConflict()
	}
	now := time.Now().UTC()
	d.Revision = uuid.NewString()
	d.Answer = p.Command.Answer
	d.ResolvedBy = p.Command.Actor
	d.ResolvedAt = &now
	d.ConsumptionState = "settled"
	record.Decision = d
	out = daemonproto.DispatchSettlementReceipt{Version: 1, Binding: p.Binding, EffectID: p.EffectID, Kind: "resolve", CommandDigest: p.CommandDigest, AppliedGeneration: p.Handle.Generation, Result: "applied", AcknowledgedAt: now, Command: p.Command, Resolution: daemonproto.DispatchSettlementResolution{EscalationID: d.ID, TaskID: d.EntityRef, PreviousRevision: c.revision, Revision: d.Revision, Answer: d.Answer, ResolvedBy: d.ResolvedBy, ResolvedAt: now}}
	err = t.withDecisionPermit(ctx, c, func() error {
		if e := t.ReplaceTaskDecision(ctx, c.revision, record); e != nil {
			return e
		}
		// An unlinked, structured audit retains its subject identity after task
		// deletion. It is written on this transaction, never through a root service.
		audit, e := json.Marshal(struct{ TaskID, DecisionID, RunID, EffectID, Answer string }{c.task, c.decision, p.Binding.RunID, p.EffectID, d.Answer})
		if e != nil {
			return e
		}
		if _, e = t.CreateWorkLog(ctx, model.CreateWorkLog{AgentName: p.Command.Actor, EventType: model.WorkLogEventProgress, Summary: string(audit), CreatedAt: &now}); e != nil {
			return e
		}
		if e = t.PutDecisionSettlement(ctx, out); e != nil {
			return e
		}
		result, e := t.tx.ExecContext(ctx, `UPDATE decision_consumption_claims SET state='settled' WHERE preparation_id=? AND state='accepted'`, c.preparation)
		if e != nil {
			return e
		}
		return requireRowsAffected(result, "settle decision consumption", model.ErrConflict)
	})
	return out, err
}
