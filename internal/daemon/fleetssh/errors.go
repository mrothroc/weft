package fleetssh

import (
	"errors"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

const (
	codeHostPinMissing    = "FLEET_HOST_PIN_MISSING"
	codeHostPinMismatch   = "FLEET_HOST_PIN_MISMATCH"
	codeClientKeyRejected = "FLEET_CLIENT_KEY_REJECTED"
	codeEnrollmentRevoked = "FLEET_ENROLLMENT_REVOKED"
	// codeEnrollmentChanged cancels a live channel whose committed session is
	// fenced (rotation, re-enrollment or scope change). It is not definitive:
	// the owner may dial again from the new committed snapshot.
	codeEnrollmentChanged  = "FLEET_ENROLLMENT_CHANGED"
	codeBuildMismatch      = "FLEET_BUILD_MISMATCH"
	codeContractMismatch   = "FLEET_CONTRACT_MISMATCH"
	codeEnrollmentMismatch = "FLEET_ENROLLMENT_MISMATCH"
	codeWrongMode          = "FLEET_WRONG_MODE"
	codeSSHConfig          = "FLEET_SSH_CONFIG_INVALID"
	codeSSHFailed          = "FLEET_SSH_FAILED"
	codePreflightFailed    = "FLEET_PREFLIGHT_FAILED"
	codePreflightTimeout   = "FLEET_PREFLIGHT_TIMEOUT"
	codePeerUnavailable    = "FLEET_PEER_UNAVAILABLE"
	codeMethodNotSupported = "METHOD_NOT_SUPPORTED"
)

func refusalCode(code string) *transport.ProtocolError {
	return &transport.ProtocolError{Code: code, Message: "fleet session refused"}
}

// peerUnavailable reports an authenticated channel whose forced launcher
// ended before any peer frame: the peer is missing or exited before init.
// The message is fixed. Only the remote exit status crosses this boundary;
// remote output is operator-host data and is never relayed.
func peerUnavailable(remoteExitStatus int) *transport.ProtocolError {
	return &transport.ProtocolError{
		Code: codePeerUnavailable,
		Message: "the worker host accepted the enrolled key, but the worker-side peer (weft worker ssh-peer) " +
			"is missing or exited before init; install or repair it behind the fixed launcher",
		Details: map[string]any{"remote_exit_status": remoteExitStatus},
	}
}

func errorCode(err error) string {
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		return coded.ErrorCode()
	}
	return ""
}

// declaredFleetCode reports whether code is one of fleetssh's own fixed
// constants. A dynamic ErrorCode() (for example a lease token echoed by a
// workspace host) is not a declared code and must never reach a log line.
func declaredFleetCode(code string) bool {
	switch code {
	case codeHostPinMissing, codeHostPinMismatch, codeClientKeyRejected,
		codeEnrollmentRevoked, codeEnrollmentChanged, codeBuildMismatch,
		codeContractMismatch, codeEnrollmentMismatch, codeWrongMode,
		codeSSHConfig, codeSSHFailed, codePreflightFailed, codePreflightTimeout,
		codePeerUnavailable, codeMethodNotSupported:
		return true
	default:
		return false
	}
}

func isDefinitive(code string) bool {
	switch code {
	case codeHostPinMissing, codeHostPinMismatch, codeClientKeyRejected,
		codeEnrollmentRevoked, codeBuildMismatch, codeContractMismatch,
		codeEnrollmentMismatch, codeWrongMode, codeSSHConfig, codePreflightFailed:
		return true
	default:
		return false
	}
}

// Only fixed codes cross the boundary. Parser and authority error text and
// details can contain untrusted or locally sensitive values.
func safeRefusal(code string) *transport.ProtocolError {
	if isDefinitive(code) {
		return refusalCode(code)
	}
	switch code {
	case codePreflightTimeout, codeMethodNotSupported, daemonproto.CodeNotRegistered,
		transport.ProtocolCodeInvalidMessage, transport.ProtocolCodeInvalidRequest,
		transport.ProtocolCodeInvalid, transport.ProtocolCodeFrameTooLarge,
		transport.ProtocolCodeTimeout, transport.ProtocolCodeForbidden:
		return refusalCode(code)
	default:
		return refusalCode(transport.ProtocolCodeInternal)
	}
}
