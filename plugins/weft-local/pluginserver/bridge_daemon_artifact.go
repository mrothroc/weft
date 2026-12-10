package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// handleArtifact serves one sealed artifact request for a pool acquisition
// inside its lease mutation (non-terminal mode). The author is the registered
// executing worker and the run context is the provider's own, exactly as for
// RunState; the hook, attestation proof and acknowledgment checks are the same
// service.RunArtifact the ad hoc coordinator uses. A definitive refusal rolls
// the hook's effects back and is answered as a typed refusal.
func (b *daemonWorkerBackend) handleArtifact(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, r, err := hostproto.DecodeWorkerArtifactParams(raw)
	if err != nil {
		return nil, err
	}
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	return b.mutateExecution(ctx, raw, "artifact", func(scoped *daemonWorkerBackend, ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		return scoped.poolArtifact(ctx, p, r)
	})
}

func (b *daemonWorkerBackend) poolArtifact(ctx context.Context, p hostproto.WorkerArtifactParams, r executor.ArtifactRequest) (json.RawMessage, error) {
	c, err := b.runStateContext(ctx, daemonproto.WorkerRunStateParams{WorkerExecutionBinding: p.WorkerExecutionBinding})
	if err != nil {
		return nil, err
	}
	if err = b.requireParentFence(ctx, c); err != nil {
		return nil, err
	}
	result := hostproto.WorkerArtifactResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1}
	key := poolArtifactKey(c.AuthorRef, c.Subject.Store, p, r)
	// The same operation answers with its exact committed receipt and never
	// repeats the effect; a changed input under the same key is refused.
	if recorded, err := sqlite.ReadPoolArtifactReceipt(ctx, b.store, key); err == nil {
		result.Ack, result.Refusal = recorded.Ack, recorded.Refusal
		return encodePoolArtifactResult(result, p, r)
	} else if errors.Is(err, sqlite.ErrPoolArtifactConflict) {
		return nil, daemonproto.ErrorWithKind(daemonproto.CodeInvalidParams, err.Error(), "artifact_receipt_conflict")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var effectErr error
	if r.Binding.TaskRef != c.Subject.TaskRef || r.Binding.WorkflowDigest != c.Workflow.SHA256 {
		effectErr = executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
	} else {
		if err = sqlite.AdhocSavepoint(ctx, b.store, true); err != nil {
			return nil, err
		}
		effect := service.RunArtifact{StageRead: runstate.New(filepath.Join(c.ScopeID, ".weft", "daemon.db")).ReadStageBinding, Root: c.ScopeID, StoreID: c.Subject.Store, Parent: c.AuthorRef, Run: c.Run, Execution: c.ExecutionID}
		result.Ack, effectErr = effect.Invoke(ctx, b.store, newArtifactTaskService(b.store, c.ScopeID).InTransaction(b.store), r, p.ArtifactFeedbackVersion)
		if effectErr != nil {
			if err = sqlite.AdhocSavepoint(ctx, b.store, false); err != nil {
				return nil, err
			}
		}
	}
	if effectErr != nil {
		result.Ack = nil
		result.Refusal = "ARTIFACT_HOOK_FAILED"
		var failure *executor.ArtifactError
		if errors.As(effectErr, &failure) {
			result.Refusal = failure.Reason
		}
	}
	// The receipt commits with the hook's effects, or neither does.
	if err = sqlite.PutPoolArtifactReceipt(ctx, b.store, key, c.Subject.TaskRef, sqlite.PoolArtifactReceipt{Version: 1, Ack: result.Ack, Refusal: result.Refusal}); err != nil {
		return nil, err
	}
	return encodePoolArtifactResult(result, p, r)
}

func encodePoolArtifactResult(result hostproto.WorkerArtifactResult, p hostproto.WorkerArtifactParams, r executor.ArtifactRequest) (json.RawMessage, error) {
	raw, err := hostproto.MarshalResult(result, "worker artifact")
	if err != nil {
		return nil, err
	}
	_, err = hostproto.DecodeWorkerArtifactResult(raw, p, r)
	return raw, err
}

// poolArtifactKey names one operation of one registered acquisition; the
// request digest covers the sealed request and its negotiated feedback version.
func poolArtifactKey(worker, store string, p hostproto.WorkerArtifactParams, r executor.ArtifactRequest) sqlite.PoolArtifactKey {
	return sqlite.PoolArtifactKey{Worker: worker, Store: store, Execution: p.ExecutionID, Run: *p.Run, Operation: r.OperationKey, Request: executor.ArtifactDigest([]string{r.InputDigest, strconv.Itoa(p.ArtifactFeedbackVersion)})}
}

// handleArtifactInspect reads the exact committed receipt for the registered
// worker's request. It takes no lease mutation, invokes no hook and works
// after the grant is gone; it never grants authority for a fresh effect.
func (b *daemonWorkerBackend) handleArtifactInspect(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, r, err := hostproto.DecodeWorkerArtifactParams(raw)
	if err != nil {
		return nil, err
	}
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	store, err := sqlite.AdhocStoreID(ctx, b.store)
	if err != nil {
		return nil, err
	}
	result := hostproto.WorkerArtifactInspectResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1}
	recorded, err := sqlite.ReadPoolArtifactReceipt(ctx, b.store, poolArtifactKey(b.requestBinding(ctx).workerID, store, p, r))
	switch {
	case err == nil:
		result.Found = true
		result.Result = &hostproto.WorkerArtifactResult{WorkerExecutionBinding: p.WorkerExecutionBinding, Version: 1, Ack: recorded.Ack, Refusal: recorded.Refusal}
	case errors.Is(err, sqlite.ErrPoolArtifactConflict):
		return nil, daemonproto.ErrorWithKind(daemonproto.CodeInvalidParams, err.Error(), "artifact_receipt_conflict")
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	out, err := hostproto.MarshalResult(result, "worker artifact inspection")
	if err != nil {
		return nil, err
	}
	_, err = hostproto.DecodeWorkerArtifactInspectResult(out, p, r)
	return out, err
}
