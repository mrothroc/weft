package sqlite

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func ReserveAdhocReferenceGuard(ctx context.Context, tx storage.Store, p daemonproto.AdhocEffectParams) error {
	if err := checkAdhocReservationAvailable(ctx, tx, p.Operation.Scope.TaskRef); err != nil {
		return err
	}
	if err := CheckAdhocTaskScope(ctx, tx, p.Operation.Scope); err != nil {
		return err
	}
	q, err := completionSQL(tx)
	if err != nil {
		return err
	}
	c := p.Reference.Claims
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	r, err := q.ExecContext(ctx, `INSERT INTO adhoc_task_guards(task_id,binding_id,reservation_id,authority_id,authority_locator,run_id,attempt,lease_token,lease_generation,actor_id,source_root,request_digest,phase,receipt,issuer_epoch,lease_fingerprint,provider_namespace,store_id,provider_partition,task_lifetime,task_generation) VALUES(?,?,?,?,'',?,?,'',?,?,?,?,'reserved',?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, c.TaskRef, c.BindingID, c.ReservationID, c.IssuerID, c.Run.RunID, c.Run.Attempt, c.LeaseGeneration, c.ActorID, c.SourceRoot, c.RequestDigest, raw, c.IssuerEpoch, c.LeaseFingerprint, c.ProviderNamespace, c.StoreID, c.ProviderPartition, c.TaskLifetime, c.TaskGeneration)
	if err != nil {
		return err
	}
	count, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return model.ErrConflict
	}
	// Capture the unclaimed entry state before ClaimForCompletionLock changes it.
	// Reservation, claim and lock share the coordinator's savepoint.
	_, err = q.ExecContext(ctx, `UPDATE designs SET replacement_binding=?,replacement_revision=NULL
 WHERE task_id IN (SELECT id FROM tasks WHERE id=? AND status='needs_design' AND coalesce(claimed_by,'')='')
 AND retired=0 AND status='draft' AND author<>?`, c.BindingID, c.TaskRef, c.ActorID)
	return err
}

func RequireAdhocReferenceGuard(ctx context.Context, tx storage.Store, p daemonproto.AdhocEffectParams) (string, error) {
	q, err := completionSQL(tx)
	if err != nil {
		return "", err
	}
	var phase string
	var raw []byte
	if err = q.QueryRowContext(ctx, `SELECT phase,receipt FROM adhoc_task_guards WHERE task_id=? AND issuer_epoch<>'' AND lease_token='' AND authority_locator=''`, p.Operation.Scope.TaskRef).Scan(&phase, &raw); err != nil {
		return "", daemonproto.AdhocReferenceFailure("adhoc_reference_cross_lease")
	}
	var claims daemonproto.AdhocEffectClaims
	if err = daemonproto.DecodeClosed(raw, &claims); err != nil {
		return "", daemonproto.AdhocReferenceFailure("adhoc_reference_cross_lease")
	}
	if _, err = daemonproto.AdhocReferenceClaimsDigest(claims); err != nil {
		return "", err
	}
	if err = daemonproto.MatchAdhocReservation(claims, p.Reference.Claims); err != nil {
		return "", err
	}
	return phase, nil
}

func SetAdhocReferenceGuardPhase(ctx context.Context, tx storage.Store, p daemonproto.AdhocEffectParams, phase string) error {
	if _, err := RequireAdhocReferenceGuard(ctx, tx, p); err != nil {
		return err
	}
	q, err := completionSQL(tx)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE adhoc_task_guards SET phase=? WHERE binding_id=?`, phase, p.Operation.BindingID)
	return err
}
func ReleaseAdhocReferenceGuard(ctx context.Context, tx storage.Store, p daemonproto.AdhocEffectParams) error {
	if _, err := RequireAdhocReferenceGuard(ctx, tx, p); err != nil {
		return err
	}
	return releaseAdhocTask(ctx, tx, p.Operation.Scope.TaskRef, p.Operation.BindingID, p.Operation.ActorID)
}

type adhocEscalationPauseKey struct{}

type adhocEscalationPause struct {
	tx        *txStore
	task      string
	operation string
}

// AuthorizeAdhocEscalationPause narrows the shared pause to the signed task effect.
func AuthorizeAdhocEscalationPause(ctx context.Context, store storage.Store, p daemonproto.AdhocEffectParams) (context.Context, error) {
	tx, ok := store.(*txStore)
	binding, _ := ctx.Value(adhocMutationKey{}).(string)
	if !ok || binding == "" || binding != p.Operation.BindingID || p.Operation.Kind != "escalate" {
		return ctx, model.ErrConflict
	}
	phase, err := RequireAdhocReferenceGuard(ctx, tx, p)
	if err != nil {
		return ctx, err
	}
	if phase != "active" {
		return ctx, model.ErrConflict
	}
	return context.WithValue(ctx, adhocEscalationPauseKey{}, adhocEscalationPause{tx, p.Operation.Scope.TaskRef, p.Operation.OperationID}), nil
}
