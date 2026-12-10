package enqueue

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// GuardedSQLiteEnqueuer adapts a store and lifecycle backend for guarded dispatch fixtures.
type GuardedSQLiteEnqueuer struct {
	store   storage.DispatchAdmissionStore
	backend daemonproto.DispatchLifecycleBackend
}

func NewGuardedSQLiteEnqueuer(store storage.Store, backend daemonproto.DispatchLifecycleBackend) (mcp.LocalQueueEnqueuer, error) {
	port, ok := store.(storage.DispatchAdmissionStore)
	if !ok || backend == nil {
		return nil, guardedRequired()
	}
	return &GuardedSQLiteEnqueuer{store: port, backend: dispatch.NewCheckedLifecycleBackend(backend)}, nil
}
func guardedRequired() error {
	return daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "dispatch lifecycle authority is required", daemonproto.ErrorKindLifecycleRequired)
}
func (e *GuardedSQLiteEnqueuer) Enqueue(context.Context, mcp.LocalQueueSpec) error {
	return guardedRequired()
}
func (e *GuardedSQLiteEnqueuer) contract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	if e == nil || e.store == nil || e.backend == nil {
		return daemonproto.DispatchLifecycleContractResult{}, guardedRequired()
	}
	p, err := e.store.DispatchAcceptanceContract(ctx)
	if err != nil {
		return p, guardedRequired()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return p, guardedRequired()
	}
	p, err = daemonproto.DecodeDispatchLifecycleContractResult(raw)
	if err != nil {
		return p, guardedRequired()
	}
	lifecycle, err := e.backend.Contract(ctx)
	if err != nil || lifecycle.ProviderNamespace != p.ProviderNamespace {
		return p, guardedRequired()
	}
	return p, nil
}
func (e *GuardedSQLiteEnqueuer) ValidateRunContract(ctx context.Context) error {
	_, err := e.contract(ctx)
	return err
}
func (e *GuardedSQLiteEnqueuer) ValidateLifecycleContract(ctx context.Context) error {
	_, err := e.contract(ctx)
	return err
}
func (e *GuardedSQLiteEnqueuer) SubmissionDedupContract(ctx context.Context) (dispatch.SubmissionDedupAttestation, error) {
	p, err := e.contract(ctx)
	if err != nil {
		return dispatch.SubmissionDedupAttestation{}, err
	}
	return dispatch.SubmissionDedupAttestation{Contract: hostproto.PoolAdmissionDedupContract, NamespaceID: p.ProviderNamespace}, nil
}
func (e *GuardedSQLiteEnqueuer) SubmitDispatch(ctx context.Context, raw json.RawMessage) (hostproto.EnqueueResult, error) {
	request, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	var body dispatch.EnqueueRequest
	if err = jsonstrict.Decode(request.Request, &body, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return hostproto.EnqueueResult{}, daemonproto.ErrorWithKind(daemonproto.CodeInvalidParams, "dispatch request refused", "strict_json_upgrade_required")
	}
	if e == nil || e.store == nil || e.backend == nil {
		return hostproto.EnqueueResult{}, guardedRequired()
	}
	result, err := e.store.SubmitDispatch(ctx, raw, service.SchedulerDispatchAdmissionPolicy(request.LifecycleBinding.RepoRoot))
	if err != nil {
		return hostproto.EnqueueResult{}, dispatch.SafeLifecycleDiagnostic(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return hostproto.EnqueueResult{}, daemonproto.Error(hostproto.CodeInternal, "dispatch acceptance unavailable")
	}
	return hostproto.DecodeGuardedEnqueueResult(encoded, request)
}

// LifecycleBackend and admission share the caller's existing store and policy.
func (e *GuardedSQLiteEnqueuer) LifecycleBackend(ctx context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	if _, err := e.contract(ctx); err != nil {
		return nil, err
	}
	return e.backend, nil
}

var _ dispatch.GuardedQueueBackend = (*GuardedSQLiteEnqueuer)(nil)
