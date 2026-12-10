package dispatch

import (
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// PlacementRefusalForDisplay projects a typed refusal onto the public wire
// contract without disclosing provider diagnostics or an enclosing error's text.
func PlacementRefusalForDisplay(err error) *transport.ProtocolError {
	var unregistered *daemonproto.UnregisteredPlacementError
	var disabled *daemonproto.DisabledPlacementProviderError
	var mismatch *daemonproto.PlacementOwnerMismatchError
	var refused *daemonproto.PlacementProviderRefusalError
	var public error
	switch {
	case errors.As(err, &unregistered):
		public = unregistered
	case errors.As(err, &disabled):
		public = disabled
	case errors.As(err, &mismatch):
		public = mismatch
	case errors.As(err, &refused):
		public = &daemonproto.PlacementProviderRefusalError{
			Placement: refused.Placement, ProviderCode: refused.ProviderCode, Retryable: refused.Retryable,
		}
	default:
		return nil
	}
	wire, _ := daemonproto.EncodePlacementError(public)
	return wire
}
