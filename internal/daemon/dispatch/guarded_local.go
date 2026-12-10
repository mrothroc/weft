package dispatch

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// GuardedQueueBackend is a complete local admission port; a primitive queue
// cannot acquire lifecycle authority by implementing only tokenless Enqueue.
type GuardedQueueBackend interface {
	LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error)
	SubmitDispatch(context.Context, json.RawMessage) (hostproto.EnqueueResult, error)
}

func (e *LocalEnqueuer) LifecycleBackend(ctx context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	if e == nil || e.backend == nil {
		return nil, NewProviderLifecycleUnavailable("local", "lifecycle backend", nil)
	}
	port, ok := e.backend.(GuardedQueueBackend)
	if !ok {
		return nil, NewProviderLifecycleUnavailable("local", "guarded queue backend", nil)
	}
	backend, err := port.LifecycleBackend(ctx)
	if err != nil {
		return nil, NewProviderLifecycleUnavailable("local", "lifecycle backend", err)
	}
	if backend == nil {
		return nil, NewProviderLifecycleUnavailable("local", "lifecycle backend", nil)
	}
	return NewCheckedLifecycleBackend(backend), nil
}

func (e *LocalEnqueuer) SubmitGuarded(ctx context.Context, params hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	_, body, err := GuardedSubmissionRequest(params)
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	if e == nil || e.backend == nil {
		return hostproto.EnqueueResult{}, NewProviderLifecycleUnavailable("local", "guarded queue backend", nil)
	}
	port, ok := e.backend.(GuardedQueueBackend)
	if !ok {
		return hostproto.EnqueueResult{}, NewProviderLifecycleUnavailable("local", "guarded queue backend", nil)
	}
	params.AvailableExecutors = append([]string{}, OfferedExecutors(body.RequiredEngine, e.availableExecutors, e.inventoryExecutors)...)
	raw, err := json.Marshal(params)
	if err != nil {
		return hostproto.EnqueueResult{}, rejectedSubmission(SafeLifecycleDiagnostic(err))
	}
	result, err := port.SubmitDispatch(ctx, raw)
	if err != nil {
		return hostproto.EnqueueResult{}, GuardedSubmissionFailure(err, params)
	}
	encoded, err := json.Marshal(result)
	if err == nil {
		result, err = hostproto.DecodeGuardedEnqueueResult(encoded, params)
	}
	if err != nil {
		return hostproto.EnqueueResult{}, GuardedSubmissionFailure(err, params)
	}
	return result, nil
}

func (e *LocalEnqueuer) CheckPoolAdmission(ctx context.Context, params daemonproto.PoolAdmissionCheckParams) (string, error) {
	if e == nil {
		return "", nil
	}
	if port, ok := e.backend.(PoolAdmissionChecker); ok {
		return port.CheckPoolAdmission(ctx, params)
	}
	return "", nil
}

var _ GuardedProvider = (*LocalEnqueuer)(nil)
var _ PoolAdmissionChecker = (*LocalEnqueuer)(nil)
