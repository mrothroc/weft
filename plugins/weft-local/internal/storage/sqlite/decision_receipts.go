package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func (t *txStore) PutDecisionPublication(ctx context.Context, r daemonproto.OutsideDecisionPublicationReceipt) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = daemonproto.DecodeOutsideDecisionPublicationReceipt(body); err != nil {
		return err
	}
	// Replay compares the original receipt before consulting mutable decision
	// state, which may have advanced since publication. This is storage only;
	// the use case must separately authenticate every replay before calling it.
	old, err := t.ReadDecisionPublication(ctx, r.ProviderNamespace, r.OutcomeID)
	if err == nil {
		raw, e := json.Marshal(old)
		if e != nil {
			return e
		}
		if !bytes.Equal(raw, body) {
			return decisionConflict()
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	record, err := t.ReadTaskDecision(ctx, r.DecisionID)
	if err != nil {
		return err
	}
	d := record.Decision
	if record.ProviderNamespace != r.ProviderNamespace || d.OutcomeID != r.OutcomeID || d.EntityRef != r.EntityRef || d.Revision != r.DecisionRevision || record.Source == nil {
		return decisionConflict()
	}
	digest, err := daemonproto.OutsideDecisionSourceDigest(*record.Source)
	if err != nil {
		return err
	}
	if digest != r.SourceBindingDigest {
		return decisionConflict()
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO decision_publication_receipts(receipt_id,provider_namespace,outcome_id,decision_id,receipt) VALUES(?,?,?,?,?)`, r.ReceiptID, r.ProviderNamespace, r.OutcomeID, r.DecisionID, body)
	return decisionConstraintError(err)
}
func (t *txStore) ReadDecisionPublication(ctx context.Context, namespace, outcome string) (daemonproto.OutsideDecisionPublicationReceipt, error) {
	var body []byte
	if err := t.tx.QueryRowContext(ctx, `SELECT receipt FROM decision_publication_receipts WHERE provider_namespace=? AND outcome_id=?`, namespace, outcome).Scan(&body); err != nil {
		return daemonproto.OutsideDecisionPublicationReceipt{}, err
	}
	return daemonproto.DecodeOutsideDecisionPublicationReceipt(body)
}
func (t *txStore) PutDecisionSettlement(ctx context.Context, r daemonproto.DispatchSettlementReceipt) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = daemonproto.DecodeDispatchSettlementReceipt(body); err != nil {
		return err
	}
	old, err := t.ReadDecisionSettlement(ctx, r.Binding, r.EffectID)
	if err == nil {
		raw, e := json.Marshal(old)
		if e != nil {
			return e
		}
		if !bytes.Equal(raw, body) {
			return decisionConflict()
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	record, err := t.ReadTaskDecision(ctx, r.Resolution.EscalationID)
	if err != nil {
		return err
	}
	d := record.Decision
	if record.RepoRoot != r.Binding.RepoRoot || d.EntityRef != r.Resolution.TaskID || d.Revision != r.Resolution.Revision || d.ResolvedAt == nil || !d.ResolvedAt.Equal(r.Resolution.ResolvedAt) || d.Answer != r.Resolution.Answer || d.ResolvedBy != r.Resolution.ResolvedBy || d.ConsumptionState != "settled" {
		return decisionConflict()
	}
	b := r.Binding
	_, err = t.tx.ExecContext(ctx, `INSERT INTO decision_settlement_receipts(authority_id,scope,admission_key,run_id,effect_id,receipt) VALUES(?,?,?,?,?,?)`, b.AuthorityID, b.Scope, b.ProviderAdmissionKey, b.RunID, r.EffectID, body)
	return decisionConstraintError(err)
}
func (t *txStore) ReadDecisionSettlement(ctx context.Context, b daemonproto.DispatchLifecycleBinding, effect string) (daemonproto.DispatchSettlementReceipt, error) {
	var body []byte
	if err := t.tx.QueryRowContext(ctx, `SELECT receipt FROM decision_settlement_receipts WHERE authority_id=? AND scope=? AND admission_key=? AND run_id=? AND effect_id=?`, b.AuthorityID, b.Scope, b.ProviderAdmissionKey, b.RunID, effect).Scan(&body); err != nil {
		return daemonproto.DispatchSettlementReceipt{}, err
	}
	r, err := daemonproto.DecodeDispatchSettlementReceipt(body)
	if err == nil && r.Binding != b {
		return r, decisionConflict()
	}
	return r, err
}
