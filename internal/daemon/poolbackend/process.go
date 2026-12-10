package poolbackend

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

// Process provides the core pool's process recording and hold operations.
type Process struct {
	Store *poolstore.Store
}

func (p Process) Call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method != daemonproto.MethodWorkerProcessRecord {
		return nil, fmt.Errorf("%w: unsupported core pool process method %q", poolstore.ErrInvalid, method)
	}
	params, err := daemonproto.DecodeWorkerProcessRecordParams(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", poolstore.ErrInvalid, err)
	}
	ref, err := p.Store.ProcessExecutionRef(ctx, params.Binding)
	if err != nil {
		return nil, err
	}
	result, err := p.Store.RecordProcessLaunch(ctx, ref, params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

func (p Process) ListProcessHolds(ctx context.Context) ([]poolstore.ProcessHold, error) {
	return p.Store.ListProcessHolds(ctx)
}

func (p Process) ReleaseProcessHold(ctx context.Context, params daemonproto.WorkerReleaseHoldParams, actor, actorSource string) (daemonproto.WorkerReleaseHoldResult, error) {
	return p.Store.ReleaseProcessHold(ctx, params, actor, actorSource)
}

func (p Process) ApplyProcessRecovery(ctx context.Context, params daemonproto.WorkerProcessRecoveryApplyParams, principal string) (daemonproto.WorkerProcessRecoveryApplyResult, error) {
	return p.Store.ApplyProcessRecovery(ctx, params, principal)
}
