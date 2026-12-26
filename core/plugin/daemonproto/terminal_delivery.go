package daemonproto

import (
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/plugin/transport"
)

const codeCompleteDelivery = "COMPLETE_DELIVERY"

// EncodeWorkerCompleteRefusal is for an authenticated transport refusal proving
// that Complete did not write. The caller supplies a neutral reason.
func EncodeWorkerCompleteRefusal(reason string) *transport.ProtocolError {
	if !validCompleteRefusalReason(reason) {
		return Error(CodeInternal, "unknown completion refusal reason")
	}
	err := ErrorWithKind(codeCompleteDelivery, "completion refused", "rejected")
	err.Details["reason"] = reason
	return err
}

// EncodeWorkerCompleteRetry is for a transport response authorizing an identical
// replay. Set noWrite only when the transport proves the attempt made no write.
func EncodeWorkerCompleteRetry(noWrite bool) *transport.ProtocolError {
	kind := "retry_unknown"
	if noWrite {
		kind = "retry_unsubmitted"
	}
	return ErrorWithKind(codeCompleteDelivery, "completion delivery temporarily unavailable", kind)
}

func validCompleteRefusalReason(reason string) bool {
	switch reason {
	case "evidence_required", "invalid_evidence", "execution_failed", "result_required":
		return true
	}
	if len(reason) == 0 || len(reason) > 256 || !utf8.ValidString(reason) {
		return false
	}
	for _, r := range reason {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

type completeRefusal struct{ reason string }

func (e *completeRefusal) Error() string                         { return "completion refused: " + e.reason }
func (*completeRefusal) TerminalReportUnsubmitted() bool         { return true }
func (e *completeRefusal) TerminalReportRejectionReason() string { return e.reason }

type completeRetry struct{ noWrite bool }

func (*completeRetry) Error() string { return "completion delivery temporarily unavailable" }

// DecodeWorkerCompleteDeliveryError consumes only a correlated Complete reply
// from the bound daemon transport. Message text has no effect on disposition.
func DecodeWorkerCompleteDeliveryError(wire *transport.ProtocolError) error {
	if wire == nil {
		return nil
	}
	if wire.Code != codeCompleteDelivery {
		return wire
	}
	switch wire.ErrorKind() {
	case "rejected":
		reason, _ := wire.Details["reason"].(string)
		if len(wire.Details) == 2 && validCompleteRefusalReason(reason) {
			return &completeRefusal{reason: reason}
		}
	case "retry_unsubmitted", "retry_unknown":
		if len(wire.Details) == 1 {
			return &completeRetry{noWrite: wire.ErrorKind() == "retry_unsubmitted"}
		}
	}
	return wire
}

// WorkerCompleteRetry reports whether replay was authorized and, separately,
// whether the first Complete was proven unwritten.
func WorkerCompleteRetry(err error) (retry, noWrite bool) {
	if typed, ok := err.(*completeRetry); ok {
		return true, typed.noWrite
	}
	return false, false
}
