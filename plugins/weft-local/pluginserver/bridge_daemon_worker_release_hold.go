package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// This seam reads process credentials at the authorized operation, never a
// request label, registration identity or environment-provided user name.
var processHoldReleaseEUID = os.Geteuid

func (b *daemonWorkerBackend) handleReleaseHold(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()

	p, err := public.DecodeWorkerReleaseHoldParams(raw)
	if err != nil {
		return nil, public.Error(public.CodeInvalidParams, "invalid process-hold release intent")
	}
	if !b.processDrainDeclared {
		return nil, public.ErrorWithKind("NOT_FOUND", "audited process-hold release unavailable", public.ErrorKindMethodNotFound)
	}
	actor, authorized := localOperatorPrincipal()
	if !authorized {
		return nil, public.ErrorWithKind("UNAUTHORIZED", "operator process credentials required", public.ErrorKindProcessHoldOperatorRequired)
	}
	binding := b.requestBinding(ctx)
	var result public.WorkerReleaseHoldResult
	var mutationErr error
	err = b.store.WithTx(ctx, func(tx storage.Store) (returned error) {
		defer func() { mutationErr = returned }()
		port, ok := tx.(storage.ProcessHoldReleaser)
		if !ok {
			return errors.New("native process-hold writer required")
		}
		var e error
		result, e = port.ReleaseProcessHold(ctx, p, actor, time.Now, func(ctx context.Context, tx storage.Store, task, owner string) error {
			_, err := binding.taskSvc.InTransaction(tx).ReleaseAudited(ctx, task, owner, "explicit process-hold release operation="+p.OperationID)
			return err
		})
		return e
	})
	if errors.Is(err, storage.ErrProcessHoldConflict) || errors.Is(err, storage.ErrProcessHoldFence) || errors.Is(err, storage.ErrProcessHoldNotFound) {
		return nil, public.ErrorWithKind("CONFLICT", "process hold or operation revision changed", public.ErrorKindProcessHoldConflict)
	}
	if err != nil {
		if mutationErr == nil {
			return nil, public.Error(public.CodeInternal, "process-hold commit outcome unknown")
		}
		return nil, public.ErrorWithKind(public.CodeInternal, "process-hold release rolled back", "process_hold_release_failed")
	}
	resultRaw, err := json.Marshal(result)
	if err != nil {
		return nil, public.Error(public.CodeInternal, "cannot encode process-hold receipt")
	}
	if _, err = public.DecodeWorkerReleaseHoldResult(resultRaw); err != nil {
		return nil, public.Error(public.CodeInternal, "invalid process-hold receipt")
	}
	return resultRaw, nil
}
