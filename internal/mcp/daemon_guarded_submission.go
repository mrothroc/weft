package mcp

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

// LifecycleBackend uses the same pinned invoke as queue admission; it does not
// cache a namespace or create a second transport.
func (e *ProtocolEnqueuer) LifecycleBackend(ctx context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	if err := e.ValidateLifecycleContract(ctx); err != nil {
		return nil, err
	}
	return NewProtocolLifecycleBackend(e.invoke), nil
}

// SubmitGuarded preserves frozen request bytes and delegates first-admission
// inventory checks to the provider, after its historical receipt lookup.
func (e *ProtocolEnqueuer) SubmitGuarded(ctx context.Context, params hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	_, body, err := dispatch.GuardedSubmissionRequest(params)
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	if e == nil || e.invoke == nil {
		return hostproto.EnqueueResult{}, &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), "guarded enqueue", nil)}
	}
	params.AvailableExecutors = append([]string{}, dispatch.OfferedExecutors(body.RequiredEngine, e.availableExecutors, e.inventoryExecutors)...)
	raw, err := json.Marshal(params)
	if err != nil {
		return hostproto.EnqueueResult{}, &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: dispatch.SafeLifecycleDiagnostic(err)}
	}
	result, err := e.invoke(plugin.WithPrivateDiagnostics(ctx), hostproto.MethodEnqueue, raw)
	if err != nil {
		return hostproto.EnqueueResult{}, dispatch.GuardedSubmissionFailure(err, params)
	}
	out, err := hostproto.DecodeGuardedEnqueueResult(result, params)
	if err != nil {
		return hostproto.EnqueueResult{}, dispatch.GuardedSubmissionFailure(err, params)
	}
	return out, nil
}

// WithPoolAdmissionCheck opts in from the pinned daemon owner's declaration.
func (e *ProtocolEnqueuer) WithPoolAdmissionCheck(enabled bool) *ProtocolEnqueuer {
	e.poolAdmissionCheck = enabled
	return e
}

func (e *ProtocolEnqueuer) CheckPoolAdmission(ctx context.Context, p daemonproto.PoolAdmissionCheckParams) (string, error) {
	if !e.poolAdmissionCheck {
		return "", nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	if _, err := daemonproto.DecodePoolAdmissionCheckParams(raw); err != nil {
		return "", err
	}
	raw, err = e.invoke(plugin.WithPrivateDiagnostics(ctx), daemonproto.MethodPoolAdmissionCheck, raw)
	if err != nil {
		return "", err
	}
	result, err := daemonproto.DecodePoolAdmissionCheckResult(raw, p)
	if err != nil {
		return "", err
	}
	return result.Reason, nil
}

var _ dispatch.GuardedProvider = (*ProtocolEnqueuer)(nil)

var _ dispatch.PoolOptionsResolver = (*ProtocolEnqueuer)(nil)

// WithPoolOptionsResolver records the pinned daemon owner's declaration at construction.
func (e *ProtocolEnqueuer) WithPoolOptionsResolver(enabled bool) *ProtocolEnqueuer {
	e.resolvePoolOptions = enabled
	return e
}
func (e *ProtocolEnqueuer) DeclaresPoolOptions() bool { return e != nil && e.resolvePoolOptions }
func (e *ProtocolEnqueuer) ResolvePoolOptions(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if !e.DeclaresPoolOptions() || e.invoke == nil {
		return nil, dispatch.NewProviderLifecycleUnavailable(e.ProviderName(), daemonproto.MethodResolvePoolOptions, nil)
	}
	return e.invoke(plugin.WithPrivateDiagnostics(ctx), daemonproto.MethodResolvePoolOptions, raw)
}
