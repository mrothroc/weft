package adhoclease

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

// InspectRun lends a read-only view under the existing issuer witness.
// The callback must not perform RPC or acquire another connection.
func (r *ExistingIssuer) InspectRun(ctx context.Context, read func(context.Context, *sql.Tx) error) error {
	_, err := withContinuityValidation(ctx, continuityRequest{mode: continuityInspect, store: r.store, witness: r.store.continuity, existing: true, action: func(ctx context.Context, _ continuityHead) error {
		tx, err := r.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		return read(ctx, tx)
	}})
	return err
}

// ObserveGrant distinguishes a missing grant from a missing binding or epoch.
func (r *ExistingIssuer) ObserveGrant(ctx context.Context, tx *sql.Tx, scope executor.ScopeTask, v daemonproto.RunExpectation, visit executor.RunStateVisit, now time.Time) (string, error) {
	var current, attempt uint64
	if err := tx.QueryRowContext(ctx, "SELECT generation_counter,attempt_counter FROM adhoc_run_epochs WHERE run_id=?", v.RunID).Scan(&current, &attempt); err != nil {
		return "", err
	}
	if current == 0 || attempt != v.Attempt {
		return "", ErrConflict
	}
	var token, issuer, source, subject, execution, state, expires, generation string
	err := tx.QueryRowContext(ctx, `SELECT lease_token,authority_id,source_root,task_ref,owner_id,state,expires_at,generation FROM adhoc_grants WHERE run_id=? AND attempt=?`, v.RunID, v.Attempt).Scan(&token, &issuer, &source, &subject, &execution, &state, &expires, &generation)
	if errors.Is(err, sql.ErrNoRows) && *v.LeaseRequired && fmt.Sprint(current) == v.Generation {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	if token == "" || issuer != r.store.authorityID || source != scope.ScopeID || subject != scope.Subject.TaskRef || execution != v.ExecutionID || generation != v.Generation || visit.GrantFingerprint != "" && visit.GrantFingerprint != fmt.Sprintf("%x", sha256.Sum256([]byte(token))) {
		return "", ErrConflict
	}
	var phase string
	if err := tx.QueryRowContext(ctx, `SELECT phase FROM adhoc_task_bindings WHERE lease_token=? AND plugin_owner=? AND plugin_store_id=? AND task_ref=?`, token, scope.Subject.Owner, scope.Subject.Store, subject).Scan(&phase); err != nil {
		return "", err
	}
	var kind, receipt string
	err = tx.QueryRowContext(ctx, `SELECT kind,state FROM adhoc_operations WHERE lease_token=? AND run_id=? AND attempt=? AND generation=? AND kind IN ('complete','fail','escalate')`, token, v.RunID, v.Attempt, generation).Scan(&kind, &receipt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if visit.Termination != nil && kind != "" && kind != string(visit.Termination.Kind) {
		return "", ErrConflict
	}
	if receipt == "confirmed" {
		return "released", nil
	}
	if v.Settlement == "outstanding" && receipt == "pending" && visit.Termination != nil {
		return "outstanding", nil
	}
	if receipt != "" || v.Settlement == "outstanding" {
		return "", ErrConflict
	}
	if GrantReleased(state) {
		return "released", nil
	}
	if phase != "active" || state != "active" {
		return "", ErrConflict
	}
	expiry, err := timefmt.Parse(expires)
	if err != nil {
		return "", err
	}
	if fmt.Sprint(current) != generation {
		return "fenced", nil
	}
	if !now.Before(expiry) {
		return "expired", nil
	}
	return "live", nil
}
