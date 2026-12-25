package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ReplaceFailedDraft runs only in the coordinator's writer transaction. Deleting
// the guard clears the binding even if the run never publishes.
func ReplaceFailedDraft(ctx context.Context, store storage.Store, d *model.Design, revision string, r executor.ArtifactRequest) (bool, error) {
	binding, _ := ctx.Value(adhocMutationKey{}).(string)
	if binding == "" || d.Author == "" || (r.Phase != "prepare" && r.Phase != "publish") {
		return false, nil
	}
	tx, err := completionTransactionStore(store)
	if err != nil {
		return false, err
	}
	b := r.Binding
	var guard []byte
	err = tx.tx.QueryRowContext(ctx, `SELECT g.receipt FROM adhoc_task_guards g
 JOIN designs d ON d.replacement_binding=g.binding_id AND d.task_id=g.task_id
 JOIN tasks t ON t.id=g.task_id
 WHERE g.binding_id=? AND g.task_id=? AND g.phase='active'
 AND g.run_id=? AND g.attempt=? AND g.lease_generation=? AND g.actor_id=?
 AND t.claimed_by=g.actor_id AND t.locked_by=g.actor_id
 AND d.id=? AND d.retired=0 AND d.status='draft' AND d.updated_at=?
 AND NOT EXISTS(SELECT 1 FROM design_review_attestations WHERE design_id=d.id AND verdict='APPROVED')
 AND NOT EXISTS(SELECT 1 FROM design_approval_grandfathers WHERE design_id=d.id)
 AND NOT EXISTS(SELECT 1 FROM design_operator_overrides WHERE design_id=d.id)`,
		binding, b.TaskRef, b.RunID, b.Attempt, b.Generation, b.Actor, d.ID, formatTime(d.UpdatedAt)).Scan(&guard)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var claims daemonproto.AdhocEffectClaims
	if err = daemonproto.DecodeClosed(guard, &claims); err != nil {
		return false, err
	}
	ok, err := failedPublication(ctx, tx.tx, claims, d, revision)
	if err != nil || !ok {
		return false, err
	}
	var result sql.Result
	if r.Phase == "prepare" {
		result, err = tx.tx.ExecContext(ctx, `UPDATE designs SET replacement_revision=?
 WHERE replacement_binding=? AND id=? AND (replacement_revision IS NULL OR replacement_revision=?)`, revision, binding, d.ID, revision)
	} else {
		if r.ExpectedRevision != revision {
			return false, nil
		}
		result, err = tx.tx.ExecContext(ctx, `UPDATE designs SET retired=1,replacement_binding=NULL,replacement_revision=NULL
 WHERE id=? AND retired=0 AND status='draft' AND updated_at=?
 AND replacement_binding=? AND replacement_revision=?`, d.ID, formatTime(d.UpdatedAt), binding, revision)
	}
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// Match the three committed effects of one acquisition. Neither a failed
// attempt of another run nor a release by itself establishes retirement.
func failedPublication(ctx context.Context, tx *sql.Tx, current daemonproto.AdhocEffectClaims, d *model.Design, revision string) (matched bool, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.receipt,f.receipt,l.receipt
 FROM adhoc_effect_consumptions p
 JOIN adhoc_effect_consumptions f USING(issuer_id,issuer_epoch,binding_id)
 JOIN adhoc_effect_consumptions l USING(issuer_id,issuer_epoch,binding_id)
 WHERE p.outcome='receipt' AND p.effect_kind='artifact' AND p.effect_phase='active'
 AND f.outcome='receipt' AND f.effect_kind='fail' AND f.effect_phase='closing'
 AND l.outcome='receipt' AND l.effect_kind='release' AND l.effect_phase='closed'
 AND json_extract(CAST(p.receipt AS TEXT),'$.artifact.stored_ref')=?
 AND json_extract(CAST(p.receipt AS TEXT),'$.artifact.revision')=?`, d.ID, revision)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var raw [3][]byte
		if err = rows.Scan(&raw[0], &raw[1], &raw[2]); err != nil {
			return false, err
		}
		var receipts [3]daemonproto.AdhocEffectReceipt
		for i := range raw {
			if err = daemonproto.DecodeClosed(raw[i], &receipts[i]); err != nil {
				return false, err
			}
		}
		publication, failure, release := receipts[0], receipts[1], receipts[2]
		if publication.Kind != "artifact" || publication.Phase != "active" || failure.Kind != "fail" || failure.Phase != "closing" || release.Kind != "release" || release.Phase != "closed" {
			continue
		}
		if publication.Scope != current.AdhocEffectScope || publication.ActorID != d.Author ||
			publication.Run.RunID == current.Run.RunID || publication.BindingID == current.BindingID {
			continue
		}
		if matchesDraft(publication, d, revision) && sameAcquisition(publication, failure) && sameAcquisition(publication, release) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func matchesDraft(p daemonproto.AdhocEffectReceipt, d *model.Design, revision string) bool {
	a := p.Artifact
	return a != nil && a.Phase == "publish" && a.StoredRef == d.ID && a.Revision == revision &&
		a.Binding.Actor == p.ActorID && a.Binding.TaskRef == d.TaskID && a.Binding.RunID == p.Run.RunID &&
		a.Binding.Attempt == p.Run.Attempt && a.Binding.Generation == p.LeaseGeneration &&
		a.LifecycleSatisfied && a.LifecycleAcknowledged && a.Receipt != "" &&
		(a.Review == "pending" || a.Review == "revision_required")
}

func sameAcquisition(a, b daemonproto.AdhocEffectReceipt) bool {
	x, y := a.AdhocCorrelation, b.AdhocCorrelation
	x.OperationID, x.Kind = y.OperationID, y.Kind
	return x == y && a.Scope == b.Scope && a.IssuerID == b.IssuerID && a.IssuerEpoch == b.IssuerEpoch && a.Refusal == "" && b.Refusal == ""
}
