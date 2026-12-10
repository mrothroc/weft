package dispatch

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

// SchedulerBackend is the selected daemon owner's producer port. Wire records
// and correlation remain owned by the public daemon protocol.
type SchedulerBackend interface {
	SchedulerDispatchContract(context.Context) (daemonproto.SchedulerDispatchContractResult, error)
	AcquireSchedulerLease(context.Context, daemonproto.SchedulerLeaseParams) (daemonproto.SchedulerLeaseResult, error)
	ReconcileSchedulerDispatch(context.Context, daemonproto.SchedulerDispatchReconcileParams) (daemonproto.SchedulerDispatchReconcileResult, error)
	CancelSchedulerDispatch(context.Context, daemonproto.SchedulerDispatchCancelParams) (daemonproto.SchedulerDispatchCancelResult, error)
	NackSchedulerAcquisition(context.Context, daemonproto.SchedulerNackParams) (daemonproto.SchedulerAcquisitionAckResult, error)
	ExtendSchedulerAcquisition(context.Context, daemonproto.SchedulerExtendParams) (daemonproto.SchedulerExtendResult, error)
}

func schedulerCall[P, R any](ctx context.Context, method string, p P, call func(context.Context, P) (R, error)) (R, error) {
	return checkedContractCall(ctx, nil, method, p, call, daemonproto.DecodeSchedulerLifecycleRequest, func(request any, raw json.RawMessage) (any, error) {
		return daemonproto.DecodeSchedulerLifecycleResponse(method, request, raw)
	})
}

func (s *Service) SchedulerContract(ctx context.Context, b SchedulerBackend) (daemonproto.SchedulerDispatchContractResult, error) {
	var empty daemonproto.SchedulerDispatchContractResult
	if err := s.checkAdmissionBinding(); err != nil {
		return empty, err
	}
	if b == nil {
		return empty, NewProviderLifecycleUnavailable("selected daemon provider", "scheduler_lease v2 acquire/resolve", nil)
	}
	contract, err := schedulerCall(ctx, daemonproto.MethodSchedulerDispatchContract, daemonproto.DispatchLifecycleContractParams{Version: 1}, func(ctx context.Context, _ daemonproto.DispatchLifecycleContractParams) (daemonproto.SchedulerDispatchContractResult, error) {
		return b.SchedulerDispatchContract(ctx)
	})
	if err != nil {
		return empty, NewProviderLifecycleUnavailable("selected daemon provider", "scheduler_lease v2 acquire/resolve", err)
	}
	q, _, err := s.selectTaskEnqueuer("")
	if err != nil {
		return empty, err
	}
	if err = requireRunContract(ctx, q); err != nil {
		return empty, err
	}
	backend, err := poolBackend(ctx, q)
	if err != nil {
		return empty, err
	}
	lifecycle, err := backend.Contract(ctx)
	if err != nil {
		return empty, err
	}
	if lifecycle.ProviderNamespace != contract.ProviderNamespace {
		return empty, daemonproto.ErrorWithKind("CONFLICT", "scheduler provider namespace changed", daemonproto.ErrorKindLifecycleNamespace)
	}
	dedup, ok := q.(SubmissionDedupProvider)
	if !ok {
		return empty, NewProviderLifecycleUnavailable("selected daemon provider", "dedup contract", nil)
	}
	attestation, err := dedup.SubmissionDedupContract(ctx)
	if err != nil {
		return empty, err
	}
	if attestation.Contract != admissionstore.DedupContract || attestation.NamespaceID != contract.ProviderNamespace {
		return empty, dispatcherrors.ErrNamespace
	}
	return contract, nil
}
