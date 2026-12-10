package weftlocal

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (l *lazyStore) dispatchAdmissionPort(s storage.Store, err error) (storage.DispatchAdmissionStore, error) {
	if err != nil {
		return nil, err
	}
	p, ok := s.(storage.DispatchAdmissionStore)
	if !ok {
		return nil, &storage.UnsupportedCapabilityError{Capability: "dispatch_admission"}
	}
	return p, nil
}
func (l *lazyStore) SubmitDispatch(ctx context.Context, raw json.RawMessage, checks ...storage.DispatchAdmissionPolicy) (hostproto.EnqueueResult, error) {
	if _, err := decodeGuardedDaemonRequest(raw); err != nil {
		return hostproto.EnqueueResult{}, err
	}
	p, err := l.dispatchAdmissionPort(l.resolveWrite(ctx))
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	return p.SubmitDispatch(ctx, raw, checks...)
}
func (l *lazyStore) DispatchAcceptanceContract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	p, err := l.dispatchAdmissionPort(l.resolveRead(ctx))
	if err != nil {
		return daemonproto.DispatchLifecycleContractResult{}, err
	}
	return p.DispatchAcceptanceContract(ctx)
}
