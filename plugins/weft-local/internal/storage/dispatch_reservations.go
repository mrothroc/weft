package storage

import (
	"context"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// DispatchSessionReservationStore grants exclusive preliminary ownership. It is
// separate from the complete lifecycle backend and never advertises that contract.
type DispatchSessionReservationStore interface {
	ReserveDispatchSession(context.Context, daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error)
	ReleaseDispatchSession(context.Context, daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error)
}
