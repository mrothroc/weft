package pluginserver

import "wefthq.dev/weft/core/plugin/transport"

// workerProtocolCause keeps local diagnostic evidence out of the wire message.
// errors.As still resolves the protocol envelope for stdio serialization.
type workerProtocolCause struct {
	*transport.ProtocolError
	cause error
}

func (e *workerProtocolCause) Error() string {
	if e == nil || e.ProtocolError == nil {
		return "worker protocol error (nil)"
	}
	return e.ProtocolError.Error()
}
func (e *workerProtocolCause) ErrorCode() string {
	if e == nil {
		return ""
	}
	return e.ProtocolError.ErrorCode()
}
func (e *workerProtocolCause) ErrorKind() string {
	if e == nil {
		return ""
	}
	return e.ProtocolError.ErrorKind()
}

// Explicit forwarding preserves the wrapper's nil-receiver contract when the
// canonical envelope grows neutral evidence/formatting methods.
func (e *workerProtocolCause) CaptureResponseErrorWire(raw []byte, id string) {
	if e != nil {
		e.ProtocolError.CaptureResponseErrorWire(raw, id)
	}
}
func (e *workerProtocolCause) CopyValidatedErrorEvidence(dst *transport.ProtocolError, validate func([]byte, string) bool) {
	if e != nil {
		e.ProtocolError.CopyValidatedErrorEvidence(dst, validate)
	}
}
func (e *workerProtocolCause) HasValidatedErrorEvidence() bool {
	return e != nil && e.ProtocolError.HasValidatedErrorEvidence()
}
func (e *workerProtocolCause) MarkReceivedFromPlugin() {
	if e != nil && e.ProtocolError != nil {
		e.ProtocolError.MarkReceivedFromPlugin()
	}
}
func (e *workerProtocolCause) ReceivedFromPlugin() bool {
	return e != nil && e.ProtocolError.ReceivedFromPlugin()
}
func (e *workerProtocolCause) GoString() string {
	if e == nil || e.ProtocolError == nil {
		return e.Error()
	}
	return e.ProtocolError.GoString()
}
func (e *workerProtocolCause) String() string { return e.Error() }
func (e *workerProtocolCause) Unwrap() []error {
	if e == nil {
		return nil
	}
	return []error{e.ProtocolError, e.cause}
}
func retainWorkerProtocolCause(wire *transport.ProtocolError, cause error) error {
	if cause == nil {
		return wire
	}
	return &workerProtocolCause{ProtocolError: wire, cause: cause}
}
