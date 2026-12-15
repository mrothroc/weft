package sqlite

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TaskCodePair returns at most the latest verdict and its prerequisite in
// append order. A malformed newer row must never uncover an older approval.
func TaskCodePair(ctx context.Context, store storage.Store, task string) ([]model.ReviewResult, error) {
	tx, err := completionTransactionStore(store)
	if err != nil {
		return nil, err
	}
	rows, err := tx.tx.QueryContext(ctx, `SELECT id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at, evidence_json
 FROM review_results WHERE task_id=? AND release_id IS NULL AND review_type='code' AND evidence_json<>''
 ORDER BY rowid DESC LIMIT 2`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pair []model.ReviewResult
	for rows.Next() {
		row, err := scanReviewResult(rows)
		if err != nil {
			return nil, err
		}
		pair = append(pair, row)
	}
	return pair, rows.Err()
}

// TaskCompletionReceipt reads only consumed, successful terminal operations.
// Read two matches so ambiguous provenance fails even on an identical retry.
func TaskCompletionReceipt(ctx context.Context, store storage.Store, task, run string) (daemonproto.AdhocEffectReceipt, error) {
	var receipt daemonproto.AdhocEffectReceipt
	tx, err := completionTransactionStore(store)
	if err != nil {
		return receipt, err
	}
	rows, err := tx.tx.QueryContext(ctx, `SELECT receipt,scope,issuer_id,issuer_epoch,reference_id,operation_id,binding_id,claims_digest,request_digest
 FROM adhoc_effect_consumptions
 WHERE outcome='receipt' AND effect_kind='complete' AND effect_phase='closing'
 AND json_extract(CAST(scope AS TEXT),'$.task_ref')=?
 AND json_extract(CAST(receipt AS TEXT),'$.run.run_id')=?
 AND NOT EXISTS(SELECT 1 FROM adhoc_task_guards WHERE task_id=?) LIMIT 2`, task, run, task)
	if err != nil {
		return receipt, err
	}
	defer rows.Close()
	invalid := errors.New("missing, locked, ambiguous or inconsistent completion receipt")
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return receipt, err
		}
		return receipt, invalid
	}
	var raw, scope []byte
	var issuer, epoch, reference, operation, binding, claims, request string
	if err := rows.Scan(&raw, &scope, &issuer, &epoch, &reference, &operation, &binding, &claims, &request); err != nil {
		return receipt, err
	}
	if rows.Next() {
		return receipt, invalid
	}
	if err := rows.Err(); err != nil {
		return receipt, err
	}
	var owner daemonproto.AdhocEffectScope
	if daemonproto.DecodeClosed(raw, &receipt) != nil || daemonproto.DecodeClosed(scope, &owner) != nil ||
		receipt.Version != 2 || receipt.Scope != owner || owner.TaskRef != task || receipt.Run.RunID != run ||
		receipt.IssuerID != issuer || receipt.IssuerEpoch != epoch || receipt.ReferenceID != reference ||
		receipt.OperationID != operation || receipt.BindingID != binding || receipt.ReferenceClaimsDigest != claims ||
		receipt.RequestDigest != request || len(claims) != 64 || len(request) != 64 || receipt.Kind != "complete" ||
		receipt.Phase != "closing" || receipt.Refusal != "" || receipt.RefusalKind != "" {
		return receipt, invalid
	}
	return receipt, nil
}
