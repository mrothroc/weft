package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// handleDiscardHeldTmpdirRecovery is the authenticated operator entry to the
// held tmpdir discard. Actor identity comes from process credentials, never
// from the request.
func (b *daemonWorkerBackend) handleDiscardHeldTmpdirRecovery(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()

	p, err := public.DecodeWorkspaceRecoveryDiscardHeldParams(raw)
	if err != nil {
		return nil, public.Error(public.CodeInvalidParams, "invalid tmpdir recovery discard intent")
	}
	actor, authorized := localOperatorPrincipal()
	if !authorized {
		return nil, public.ErrorWithKind("UNAUTHORIZED", "operator process credentials required", public.ErrorKindTmpdirRecoveryOperatorRequired)
	}
	binding := b.requestBinding(ctx)
	var result public.WorkspaceRecoveryDiscardHeldResult
	var mutationErr error
	err = b.store.WithTx(ctx, func(tx storage.Store) (returned error) {
		defer func() { mutationErr = returned }()
		port, ok := tx.(storage.TmpdirRecoveryDiscarder)
		if !ok {
			return errors.New("native tmpdir recovery writer required")
		}
		var e error
		result, e = port.DiscardTmpdirRecoveryHold(ctx, p, actor, time.Now, func(ctx context.Context, tx storage.Store, task, owner string) error {
			_, err := binding.taskSvc.InTransaction(tx).ReleaseAudited(ctx, task, owner, "explicit tmpdir recovery discard operation="+p.OperationID)
			return err
		})
		return e
	})
	if errors.Is(err, storage.ErrTmpdirRecoveryProcessHeld) {
		return nil, public.ErrorWithKind("CONFLICT", "release the process-capacity hold first", public.ErrorKindTmpdirRecoveryProcessHeld)
	}
	if errors.Is(err, storage.ErrTmpdirRecoveryConflict) {
		return nil, public.ErrorWithKind("CONFLICT", "held tmpdir recovery row or operation changed", public.ErrorKindTmpdirRecoveryConflict)
	}
	if err != nil {
		if mutationErr == nil {
			return nil, public.Error(public.CodeInternal, "tmpdir recovery discard commit outcome unknown")
		}
		return nil, public.ErrorWithKind(public.CodeInternal, "tmpdir recovery discard rolled back", "tmpdir_recovery_discard_failed")
	}
	resultRaw, err := json.Marshal(result)
	if err != nil {
		return nil, public.Error(public.CodeInternal, "cannot encode tmpdir recovery discard receipt")
	}
	if _, err = public.DecodeWorkspaceRecoveryDiscardHeldResult(resultRaw); err != nil {
		return nil, public.Error(public.CodeInternal, "invalid tmpdir recovery discard receipt")
	}
	return resultRaw, nil
}
