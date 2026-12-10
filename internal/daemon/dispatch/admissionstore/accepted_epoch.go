package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// AcceptedProviderEpoch reads the current host fence for local post-acceptance
// settlement. It grants no provider mutation and never opens a new remote epoch.
// Immutable accepted evidence can be settled locally without another queue RPC.
func (s *Store) AcceptedProviderEpoch(ctx context.Context, r Record) (out daemonproto.DispatchLifecycleReadParams, err error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return out, err
	}
	defer func() {
		err = errors.Join(err, db.Close())
		if err != nil {
			out = daemonproto.DispatchLifecycleReadParams{}
		}
	}()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer func() {
		rollback := tx.Rollback()
		if rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
			err = errors.Join(err, rollback)
		}
	}()
	v, _, err := providerControl(ctx, tx, r)
	if err != nil {
		return out, err
	}
	if v.Outcome != "accepted" || v.Sealed {
		return out, ErrConflict
	}
	binding, err := json.Marshal(v.Provider.Binding)
	if err != nil {
		return out, ErrConflict
	}
	var generation int64
	var claim, token string
	err = tx.QueryRowContext(ctx, `SELECT generation,claim_id,token FROM dispatch_provider_handles WHERE authority_scope=? AND operation_key=? AND run_id=? AND namespace=? AND binding_digest=? AND token<>''`, r.Scope, r.Key, r.Run.RunID, v.Provider.Namespace, digest(binding)).Scan(&generation, &claim, &token)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrConflict
	}
	if err != nil {
		return out, err
	}
	out = daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: v.Provider.Binding, ExpectedProviderNamespace: v.Provider.Namespace, Handle: daemonproto.DispatchLifecycleHandle{Generation: strconv.FormatInt(generation, 10), ClaimID: claim, Token: token}}
	raw, err := json.Marshal(out)
	if err != nil {
		return out, ErrConflict
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReadParams(raw); err != nil {
		return daemonproto.DispatchLifecycleReadParams{}, ErrConflict
	}
	return out, nil
}
