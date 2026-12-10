package weftlocal

import (
	"context"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (l *lazyStore) ReserveDispatchSession(ctx context.Context, p daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return daemonproto.WorkSessionReserveResult{}, err
	}
	port, ok := s.(storage.DispatchSessionReservationStore)
	if !ok {
		return daemonproto.WorkSessionReserveResult{}, &storage.UnsupportedCapabilityError{Capability: "dispatch_session_reservation"}
	}
	return port.ReserveDispatchSession(ctx, p)
}
func (l *lazyStore) ReleaseDispatchSession(ctx context.Context, p daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return daemonproto.WorkSessionReleaseResult{}, err
	}
	port, ok := s.(storage.DispatchSessionReservationStore)
	if !ok {
		return daemonproto.WorkSessionReleaseResult{}, &storage.UnsupportedCapabilityError{Capability: "dispatch_session_reservation"}
	}
	return port.ReleaseDispatchSession(ctx, p)
}
