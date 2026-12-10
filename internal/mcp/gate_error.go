package mcp

import (
	"context"
	"errors"
	"net"
	"strings"
)

// IsTransientGateError classifies timeouts, unreachable services, unexpected EOF,
// and recognized HTTP 5xx errors as transient for gate evaluation. Its caller in
// plugins/weft-local/embeddedstorage/storage_handler_release_transitions.go degrades
// an optional dependency lookup failure to a non-blocking INFO "Subcheck Skipped"
// finding instead of failing plan review. This is the file's only live entry point,
// with a cross-package caller: a panic stub leaves embeddedstorage tests green unless
// TestBuildReleaseTransitionEvidenceDependencyFailure is present. Do not treat a
// green suite as evidence that this symbol is dead.
func IsTransientGateError(err error) bool {
	return isGateTimeout(err) || isGateServiceUnreachable(err) || isGateUnexpectedEOF(err) || isGateHTTP5xx(err)
}

func isGateTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "i/o timeout")
}

func isGateServiceUnreachable(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "dial tcp")
}

func isGateUnexpectedEOF(err error) bool {
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	return msg == "eof" ||
		strings.Contains(msg, ": eof") ||
		strings.Contains(msg, " eof")
}

// canonicalHTTP5xxPhrase maps each 5xx status code to the single reason phrase
// that actually pairs with it in a real HTTP response. Pairing each code with
// only its own phrase keeps the matcher honest: combinations like
// "500 bad gateway" or "503 internal server error" are nonsense and never
// appear upstream, so the matcher must not pretend to recognize them. Mirrors
// the cloud helper in internal/tools/v2/common/gate_error.go — keep the two
// structurally aligned per the local + cloud parity rule.
var canonicalHTTP5xxPhrase = map[string]string{
	"500": "internal server error",
	"502": "bad gateway",
	"503": "service unavailable",
	"504": "gateway timeout",
}

func isGateHTTP5xx(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, code := range []string{"500", "502", "503", "504"} {
		for _, marker := range []string{
			"http " + code,
			"status " + code,
			"statuscode " + code,
			"server error: " + code,
			code + " " + canonicalHTTP5xxPhrase[code],
		} {
			if strings.Contains(msg, marker) {
				return true
			}
		}
	}
	return false
}
