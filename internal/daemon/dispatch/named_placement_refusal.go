package dispatch

import (
	"errors"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

const maxNamedAdmissionKeyBytes = 512

// Only the host can diagnose an oversized key in the retained admission.
type namedAdmissionKeyTooLong struct{ placement string }

func (e *namedAdmissionKeyTooLong) Error() string {
	return fmt.Sprintf("Provider admission_key exceeds %d bytes. Inspect the retained admission before retrying.", maxNamedAdmissionKeyBytes)
}

func (e *namedAdmissionKeyTooLong) protocolError() *transport.ProtocolError {
	pe := daemonproto.ErrorWithKind(daemonproto.CodeInvalidParams, e.Error(), "admission_key_too_long")
	pe.Details["rule"] = "admission_key"
	pe.Details["max_bytes"] = maxNamedAdmissionKeyBytes
	pe.Details["placement"] = e.placement
	pe.Details["retryable"] = false
	return pe
}

func (e *namedAdmissionKeyTooLong) Unwrap() error { return e.protocolError() }

// PlacementRefusalForDisplay projects a typed refusal onto the public wire
// contract without disclosing provider diagnostics or an enclosing error's text.
func PlacementRefusalForDisplay(err error) *transport.ProtocolError {
	var unregistered *daemonproto.UnregisteredPlacementError
	var disabled *daemonproto.DisabledPlacementProviderError
	var mismatch *daemonproto.PlacementOwnerMismatchError
	var refused *daemonproto.PlacementProviderRefusalError
	var tooLong *namedAdmissionKeyTooLong
	var public error
	switch {
	case errors.As(err, &tooLong):
		return tooLong.protocolError()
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
