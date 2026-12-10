package daemonproto

import (
	"errors"

	"wefthq.dev/weft/core/plugin/transport"
)

// ErrorKindWorkerBindingBusy is the error_kind of a worker_register refusal,
// under code CONFLICT, from a provider that could not admit the registration
// right now: worker requests were in flight, the registration's evidence went
// stale, or its preparation budget ran out. The same registration is expected
// to succeed when sent again.
const ErrorKindWorkerBindingBusy = "worker_binding_busy"

// WorkerRegistrationBusy reports whether err is that retryable refusal. Code
// and kind must both match; CONFLICT alone also covers refusals that need an
// operator, such as a binding that still holds leases.
func WorkerRegistrationBusy(err error) bool {
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire == nil || wire.Code != transport.ProtocolCodeConflict {
		return false
	}
	kind, _ := wire.Details[ErrorKindDetailKey].(string)
	return kind == ErrorKindWorkerBindingBusy
}
