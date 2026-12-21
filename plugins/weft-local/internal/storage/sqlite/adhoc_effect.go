package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// RecordAdhocIssuerKey pins trusted public provenance in the same native
// transaction as consumption. A bootstrap change cannot reinterpret history.
func RecordAdhocIssuerKey(ctx context.Context, tx storage.Store, keyID string, key daemonproto.AdhocVerificationKey) error {
	if _, err := completionTransactionStore(tx); err != nil {
		return err
	}
	q, err := completionSQL(tx)
	if err != nil {
		return err
	}
	if _, err = q.ExecContext(ctx, `INSERT INTO adhoc_issuer_provenance(issuer_id,epoch,key_id,public_key) VALUES(?,?,?,?) ON CONFLICT(issuer_id,epoch) DO NOTHING`, key.IssuerID, key.IssuerEpoch, keyID, []byte(key.PublicKey)); err != nil {
		return err
	}
	var storedID string
	var storedKey []byte
	if err = q.QueryRowContext(ctx, `SELECT key_id,public_key FROM adhoc_issuer_provenance WHERE issuer_id=? AND epoch=?`, key.IssuerID, key.IssuerEpoch).Scan(&storedID, &storedKey); err != nil {
		return err
	}
	if storedID != keyID || !bytes.Equal(storedKey, key.PublicKey) {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	return nil
}

func AdhocTaskScope(ctx context.Context, tx storage.Store, attachment daemonproto.AdhocAttachmentScope, task string) (daemonproto.AdhocEffectScope, error) {
	q, err := completionSQL(tx)
	if err != nil {
		return daemonproto.AdhocEffectScope{}, err
	}
	var lifetime, generation string
	err = q.QueryRowContext(ctx, `SELECT i.lifetime,i.generation FROM adhoc_task_incarnations i JOIN tasks t ON t.id=i.task_id WHERE t.id=?`, task).Scan(&lifetime, &generation)
	if err != nil {
		return daemonproto.AdhocEffectScope{}, err
	}
	return attachment.Task(task, lifetime, generation), nil
}

func CheckAdhocTaskScope(ctx context.Context, tx storage.Store, scope daemonproto.AdhocEffectScope) error {
	current, err := AdhocTaskScope(ctx, tx, scope.Attachment(), scope.TaskRef)
	if err != nil || current != scope {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_stale")
	}
	return nil
}

type adhocConsumption struct {
	outcome string
	receipt json.RawMessage
}

func readAdhocConsumption(ctx context.Context, tx storage.Store, ref daemonproto.AdhocEffectReference) (adhocConsumption, error) {
	var row adhocConsumption
	q, err := completionSQL(tx)
	if err != nil {
		return row, err
	}
	digest, err := daemonproto.AdhocReferenceClaimsDigest(ref.Claims)
	if err != nil {
		return row, err
	}
	var claims, request, operation string
	err = q.QueryRowContext(ctx, `SELECT claims_digest,request_digest,operation_id,outcome,receipt FROM adhoc_effect_consumptions WHERE issuer_id=? AND reference_id=?`, ref.Claims.IssuerID, ref.Claims.ReferenceID).Scan(&claims, &request, &operation, &row.outcome, &row.receipt)
	if err != nil {
		return row, err
	}
	if claims != digest || request != ref.Claims.RequestDigest || operation != ref.Claims.OperationID {
		return row, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	return row, nil
}

func CheckAdhocOperationAvailable(ctx context.Context, tx storage.Store, issuer, operation string) error {
	q, err := completionSQL(tx)
	if err != nil {
		return err
	}
	var count int
	if err = q.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_effect_consumptions WHERE issuer_id=? AND operation_id=?`, issuer, operation).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	return nil
}

func ReadAdhocEffectReceipt(ctx context.Context, tx storage.Store, p daemonproto.AdhocEffectParams) (daemonproto.AdhocEffectResult, error) {
	digest, err := daemonproto.AdhocOperationDigest(p.Operation)
	if err != nil || digest != p.Reference.Claims.RequestDigest {
		return daemonproto.AdhocEffectResult{}, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	row, err := readAdhocConsumption(ctx, tx, p.Reference)
	if err != nil {
		return daemonproto.AdhocEffectResult{}, err
	}
	if row.outcome == "cancelled" {
		return daemonproto.AdhocEffectResult{}, daemonproto.AdhocReferenceFailure("adhoc_reference_cancelled")
	}
	var receipt daemonproto.AdhocEffectReceipt
	if err = daemonproto.DecodeClosed(row.receipt, &receipt); err != nil {
		return daemonproto.AdhocEffectResult{}, daemonproto.AdhocReferenceFailure("adhoc_reference_reused")
	}
	raw, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Historical: true, Receipt: receipt})
	if err != nil {
		return daemonproto.AdhocEffectResult{}, err
	}
	return daemonproto.DecodeAdhocEffectResult(raw, p)
}

func putAdhocConsumption(ctx context.Context, tx storage.Store, ref daemonproto.AdhocEffectReference, outcome string, receipt json.RawMessage, now time.Time) error {
	// Refuse writes outside the enclosing policy transaction.
	if _, err := completionTransactionStore(tx); err != nil {
		return err
	}
	q, err := completionSQL(tx)
	if err != nil {
		return err
	}
	c := ref.Claims
	digest, err := daemonproto.AdhocReferenceClaimsDigest(c)
	if err != nil {
		return err
	}
	scope, err := json.Marshal(c.AdhocEffectScope)
	if err != nil {
		return err
	}
	phase := "cancelled"
	if outcome == "receipt" {
		var r daemonproto.AdhocEffectReceipt
		if err = daemonproto.DecodeClosed(receipt, &r); err != nil {
			return err
		}
		phase = r.Phase
	}
	_, err = q.ExecContext(ctx, `INSERT INTO adhoc_effect_consumptions(issuer_id,reference_id,operation_id,issuer_epoch,binding_id,effect_kind,effect_phase,claims_digest,request_digest,scope,outcome,receipt,committed_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, c.IssuerID, c.ReferenceID, c.OperationID, c.IssuerEpoch, c.BindingID, c.Kind, phase, digest, c.RequestDigest, scope, outcome, []byte(receipt), timefmt.Format(now))
	return err
}

func PutAdhocEffectReceipt(ctx context.Context, tx storage.Store, p daemonproto.AdhocEffectParams, r daemonproto.AdhocEffectReceipt, now time.Time) error {
	raw, err := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: r})
	if err != nil {
		return err
	}
	if _, err = daemonproto.DecodeAdhocEffectResult(raw, p); err != nil {
		return err
	}
	receipt, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return putAdhocConsumption(ctx, tx, p.Reference, "receipt", receipt, now)
}

func ReadAdhocCancellation(ctx context.Context, tx storage.Store, p daemonproto.AdhocCancelParams) (daemonproto.AdhocCancelResult, error) {
	row, err := readAdhocConsumption(ctx, tx, p.Reference)
	if err != nil {
		return daemonproto.AdhocCancelResult{}, err
	}
	outcome := "already_committed"
	if row.outcome == "cancelled" {
		outcome = "cancelled"
	}
	r := adhocCancelResult(p, outcome, row.receipt, true)
	raw, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	return daemonproto.DecodeAdhocCancelResult(raw, p)
}

func adhocCancelResult(p daemonproto.AdhocCancelParams, outcome string, nested json.RawMessage, historical bool) daemonproto.AdhocCancelResult {
	c := p.Claims
	return daemonproto.AdhocCancelResult{Version: 2, Historical: historical, Receipt: daemonproto.AdhocCancelReceipt{Version: 1, IssuerID: c.IssuerID, ReferenceID: c.ReferenceID, ReferenceClaimsDigest: c.ReferenceClaimsDigest, OperationID: c.OperationID, RequestDigest: c.RequestDigest, CancellationID: c.CancellationID, Outcome: outcome, Receipt: nested}}
}

func PutAdhocCancellation(ctx context.Context, tx storage.Store, p daemonproto.AdhocCancelParams, now time.Time) (daemonproto.AdhocCancelResult, error) {
	tombstone, err := daemonproto.NewAdhocCancellationTombstone(p, now)
	if err != nil {
		return daemonproto.AdhocCancelResult{}, err
	}
	raw, err := json.Marshal(tombstone)
	if err != nil {
		return daemonproto.AdhocCancelResult{}, err
	}
	err = putAdhocConsumption(ctx, tx, p.Reference, "cancelled", raw, now)
	return adhocCancelResult(p, "cancelled", raw, false), err
}

// SettledAdhocClaim checks provider evidence for advice only. A missing guard
// alone cannot distinguish a retired binding from an unrelated claim.
func SettledAdhocClaim(ctx context.Context, tx storage.Store, task *model.Task) bool {
	storeTx, err := completionTransactionStore(tx)
	if err != nil || task.ClaimedAt == nil {
		return false
	}
	holds, err := competingDispatchTaskHolds(ctx, storeTx.tx, task.ID, dispatchAuthority{})
	if err != nil || holds != 0 {
		return false
	}
	sessions, err := tx.ListWorkSessions(ctx, storage.WorkSessionFilter{TaskID: task.ID})
	if err != nil {
		return false
	}
	var binding, run string
	for _, session := range sessions {
		if session.Status == model.WorkSessionStatusActive {
			return false
		}
		if session.AgentID != task.ClaimedBy || session.ExecutionSource != "daemon.adhoc" || session.Status != model.WorkSessionStatusEnded || session.Metadata["terminal_reason"] != "adhoc_binding_retired" {
			continue
		}
		if binding != "" || session.EndedAt == nil || task.ClaimedAt.After(*session.EndedAt) {
			return false
		}
		binding, run = session.Metadata["adhoc_binding_id"], session.Metadata["run_id"]
		if binding == "" || run == "" {
			return false
		}
	}
	if binding == "" {
		return false
	}
	var raw []byte
	var count int
	err = storeTx.tx.QueryRowContext(ctx, `SELECT receipt, count(*) OVER () FROM adhoc_effect_consumptions
 WHERE binding_id=? AND effect_kind='release' AND outcome='receipt' AND effect_phase='closed'`, binding).Scan(&raw, &count)
	var r daemonproto.AdhocEffectReceipt
	if err != nil || count != 1 || daemonproto.DecodeClosed(raw, &r) != nil {
		return false
	}
	store, err := AdhocStoreID(ctx, tx)
	return err == nil && r.Scope.StoreID == store && r.Scope.TaskRef == task.ID && r.ActorID == task.ClaimedBy && r.Run.RunID == run && r.BindingID == binding &&
		r.Kind == "release" && r.Phase == "closed" && r.Refusal == "" && r.RefusalKind == "" && CheckAdhocTaskScope(ctx, tx, r.Scope) == nil
}
