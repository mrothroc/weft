package daemonproto

import "wefthq.dev/weft/core/plugin/transport"

const CodeInvalidParams = transport.ProtocolCodeInvalid

func Error(code, message string) *transport.ProtocolError {
	return &transport.ProtocolError{Code: code, Message: message}
}

const (
	CodeInternal               = transport.ProtocolCodeInternalFallback
	ErrorKindMalformedLease    = "malformed_lease"
	ErrorKindNilDaemonResponse = "nil_daemon_response"
)
