package sqlite

import (
	"context"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// ReleasedCrash uses the single-terminal index on ordinary release, including
// when an earlier host did not select recovery.
func ReleasedCrash(ctx context.Context, tx storage.Store, issuer, binding string) (bool, error) {
	q, err := completionSQL(tx)
	if err != nil {
		return false, err
	}
	var found bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM adhoc_effect_consumptions WHERE issuer_id=? AND binding_id=?
 AND outcome='receipt' AND effect_kind IN ('complete','fail','escalate') AND effect_phase<>'refused'
 AND effect_phase='closing' AND json_extract(CAST(receipt AS TEXT),'$.stage_crash') IS NOT NULL
)`, issuer, binding).Scan(&found)
	return found, err
}

// RecoveredReserve checks that the signed reserve actually consumed a failure.
func RecoveredReserve(ctx context.Context, tx storage.Store, binding string) (bool, error) {
	q, err := completionSQL(tx)
	if err != nil {
		return false, err
	}
	var found bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM adhoc_effect_consumptions WHERE binding_id=? AND effect_kind='reserve'
 AND outcome='receipt' AND effect_phase='reserved'
 AND json_extract(CAST(receipt AS TEXT),'$.recover_failure') IS NOT NULL
)`, binding).Scan(&found)
	return found, err
}

// ReviewRecovery correlates committed effects. No state history text grants a retry.
func ReviewRecovery(ctx context.Context, store storage.Store, t *model.Task, d *model.Design, revision string) (*daemonproto.StageRecovery, error) {
	tx, err := completionTransactionStore(store)
	if err != nil {
		return nil, err
	}
	rows, err := tx.tx.QueryContext(ctx, `SELECT p.receipt,r.receipt,f.receipt,l.receipt
 FROM adhoc_effect_consumptions p
 JOIN adhoc_effect_consumptions r USING(issuer_id,issuer_epoch,binding_id)
 JOIN adhoc_effect_consumptions f USING(issuer_id,issuer_epoch,binding_id)
 JOIN adhoc_effect_consumptions l USING(issuer_id,issuer_epoch,binding_id)
 WHERE p.outcome='receipt' AND r.outcome='receipt' AND f.outcome='receipt' AND l.outcome='receipt'
 AND p.effect_kind='artifact' AND p.effect_phase='active'
 AND r.effect_kind='artifact' AND r.effect_phase='active'
 AND f.effect_kind='fail' AND f.effect_phase='closing'
 AND l.effect_kind='release' AND l.effect_phase='closed'
 AND json_extract(CAST(p.receipt AS TEXT),'$.artifact.stored_ref')=?
 AND json_extract(CAST(p.receipt AS TEXT),'$.artifact.revision')=?
 AND json_extract(CAST(p.receipt AS TEXT),'$.artifact.phase')='publish'
 AND json_extract(CAST(r.receipt AS TEXT),'$.artifact.phase')='prepare'
 AND json_extract(CAST(f.receipt AS TEXT),'$.stage_crash') IS NOT NULL
 AND NOT EXISTS (SELECT 1 FROM adhoc_effect_consumptions s WHERE s.effect_phase='reserved' AND json_extract(CAST(s.receipt AS TEXT),'$.recover_failure')=f.operation_id)`, d.ID, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result *daemonproto.StageRecovery
	for rows.Next() {
		var raw [4][]byte
		if err = rows.Scan(&raw[0], &raw[1], &raw[2], &raw[3]); err != nil {
			return nil, err
		}
		var receipts [4]daemonproto.AdhocEffectReceipt
		for i := range raw {
			if err = daemonproto.DecodeClosed(raw[i], &receipts[i]); err != nil {
				return nil, err
			}
		}
		p, r, f, l := receipts[0], receipts[1], receipts[2], receipts[3]
		if !sameAcquisition(p, r) || !sameAcquisition(p, f) || !sameAcquisition(p, l) {
			continue
		}
		if p.ActorID != d.Author || !matchesDraft(p, d, revision) || p.Artifact.Review != "pending" || p.Artifact.Binding.Stage != "needs_design" || l.ReleasedVersion == nil || !l.ReleasedVersion.Equal(t.UpdatedAt) {
			continue
		}
		a, c := r.Artifact, f.Crash
		if c == nil || c.PublicationKey != p.OperationID || c.Stage != "design_ready" || c.Anchor != "needs_design" || a == nil {
			continue
		}
		if a.Binding.RunID != p.Run.RunID || a.Binding.TaskRef != t.ID || a.Binding.Generation != p.LeaseGeneration || a.Binding.Attempt != p.Run.Attempt || a.Binding.Actor == "" || a.Binding.Stage != c.Stage || a.Binding.Visit != c.Visit || a.Binding.Actor == p.ActorID {
			continue
		}
		if a.Binding.WorkflowDigest != p.Artifact.Binding.WorkflowDigest || a.StoredRef != d.ID || a.Revision != revision {
			continue
		}
		if result != nil {
			return nil, model.ErrConflict
		}
		result = &daemonproto.StageRecovery{FailureID: f.OperationID, Scope: p.Scope, Updated: t.UpdatedAt, Crash: *c, Publication: *p.Artifact}
	}
	return result, rows.Err()
}
