package daemonproto

import (
	"errors"

	"encoding/json"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

// Acquisition errors are additive and carry no authority or renewal interval.
const (
	CodeLeasePreparationFailed = "LEASE_PREPARATION_FAILED"
	CodeLeaseOutcomeUnknown    = "LEASE_OUTCOME_UNKNOWN"
)

// LeaseAcquisitionError distinguishes a refused provisional grant from an
// unacknowledged commit. It never represents a renewal or ownership loss.
type LeaseAcquisitionError struct {
	Phase    string `json:"phase"`
	Category string `json:"category"`
	Outcome  string `json:"outcome"`
	Err      error  `json:"-"`
}

func (e *LeaseAcquisitionError) Error() string {
	return "lease acquisition " + e.Outcome + " (" + e.Phase + ": " + e.Category + ")"
}
func (e *LeaseAcquisitionError) Unwrap() error { return e.Err }

func LeaseAcquisitionFailure(phase, category string, unknown bool) *transport.ProtocolError {
	code, outcome := CodeLeasePreparationFailed, "not_granted"
	if unknown {
		code, outcome = CodeLeaseOutcomeUnknown, "unknown"
	}
	return &transport.ProtocolError{Code: code, Message: "cannot prepare lease acquisition", Details: map[string]any{"phase": phase, "category": category, "outcome": outcome}}
}

// DecodeLeaseAcquisitionError is shared by the provider and host ingress.
// Unknown codes retain their existing semantics; malformed new facts refuse.
func DecodeLeaseAcquisitionError(err error) error {
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire == nil || (wire.Code != CodeLeasePreparationFailed && wire.Code != CodeLeaseOutcomeUnknown) {
		return err
	}
	raw, encodeErr := json.Marshal(wire.Details)
	var facts LeaseAcquisitionError
	if encodeErr != nil || jsonstrict.Decode(raw, &facts) != nil || !validAcquisitionFacts(wire.Code, facts) {
		return ErrorWithKind(CodeInternal, "malformed lease acquisition failure", "malformed_lease_acquisition_error")
	}
	facts.Err = err
	return &facts
}

func validAcquisitionFacts(code string, facts LeaseAcquisitionError) bool {
	switch facts.Category {
	case "store_busy", "deadline_exceeded", "context_canceled", "invalid_lease", "storage_error", "binding_error", "encoding_error":
	default:
		return false
	}
	if code == CodeLeaseOutcomeUnknown {
		return facts.Outcome == "unknown" && (facts.Phase == "commit" || facts.Phase == "resolve")
	}
	if facts.Outcome != "not_granted" {
		return false
	}
	switch facts.Phase {
	case "acquire", "decode", "task_read", "bind", "encode":
		return true
	default:
		return false
	}
}
