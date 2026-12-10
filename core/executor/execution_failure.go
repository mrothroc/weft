package executor

import (
	"errors"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/internal/boundedtext"
)

// ProcessObservationFailure preserves trusted in-memory proof failures without
// rendering subprocess output or free-form provider error text as a diagnosis.
// The original cause (including structured evidence) remains available via As/Is.
func ProcessObservationFailure(err error) *ExecutionFailureError {
	var observation *execproc.ProcessObservationError
	if !errors.As(err, &observation) || observation == nil {
		return nil
	}
	reason := "PROCESS_OBSERVATION_FAILED"
	switch observation.Reason {
	case "PROCESS_DRAIN_UNCONFIRMED", "PROCESS_EVIDENCE_PERSIST_FAILED":
		reason = observation.Reason
	}
	return &ExecutionFailureError{
		Reason: reason, Message: "scope=observed_process_tree; process evidence requires inspection",
		InspectionRequired: true, Err: err,
	}
}

// FailureDiagnostic is the bounded, non-secret explanation of an engine failure.
// Reason is a stable machine code; Message is for operators, never classification.
type FailureDiagnostic struct {
	Reason           string `json:"reason"`
	Message          string `json:"message,omitempty"`
	MessageTruncated bool   `json:"message_truncated,omitempty"`
}

// TerminalInspection is the retained terminal record of a run as inspection
// reads it: the attempt, the terminal kind, the recorded failure reason and,
// when that reason carries an engine-exit tail, its parsed diagnostic.
type TerminalInspection struct {
	Attempt    uint64
	Kind       string
	Reason     string
	Diagnostic *FailureDiagnostic
	Snapshot   *SnapshotObservation `json:",omitempty"`
}

const FailureMessageLimit = 4096

// NormalizeFailureMessage preserves short messages and marks UTF-8-safe truncation.
func NormalizeFailureMessage(message string) (string, bool) {
	return boundedtext.Normalize(message, FailureMessageLimit)
}

// ExecutionFailureError retains typed adapter evidence independently of resume.
// InspectionRequired means native execution cannot be trusted without inspection;
// ordinary engine failures still use the existing Fail policy.
type ExecutionFailureError struct {
	Reason, Message    string
	InspectionRequired bool
	Err                error
}

func (e *ExecutionFailureError) Error() string { return e.Reason + ": " + e.Message }
func (e *ExecutionFailureError) Unwrap() error { return e.Err }
func (e *ExecutionFailureError) Diagnostic() FailureDiagnostic {
	message, truncated := NormalizeFailureMessage(e.Message)
	return FailureDiagnostic{Reason: e.Reason, Message: message, MessageTruncated: truncated}
}
