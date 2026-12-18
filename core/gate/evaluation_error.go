package gate

import (
	"context"
	"errors"
	"strings"
)

// ErrEvaluationBudgetExhausted marks a host-enforced declared budget. It
// preserves unavailability classification but forbids automatic replay.
var ErrEvaluationBudgetExhausted = errors.New("declared gate request budget exhausted")

// EvaluationError identifies a failure to obtain an evaluation, not a negative verdict.
// Reasons are neutral transport/execution categories; the cause remains inspectable.
type EvaluationError struct {
	Reason string
	Class  UnavailabilityClass
	Err    error
}

func (e *EvaluationError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return e.Reason
	}
	return e.Reason + ": " + e.Err.Error()
}

func (e *EvaluationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ClassifyEvaluationError returns an unavailable reason, or empty for cancellation,
// invalid input/results, and other errors that must not be waived.
func ClassifyEvaluationError(ctx context.Context, err error) string {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "evaluation_deadline"
	}
	var e *EvaluationError
	if errors.As(err, &e) && e != nil {
		switch e.Reason {
		case "transport_failure", "evaluation_deadline", "plugin_disconnected", "startup_failure", "provider_unavailable", "provider_error", "provider_busy":
			return e.Reason
		}
	}
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		switch code := coded.ErrorCode(); code {
		case "TIMEOUT":
			return "evaluation_deadline"
		case "PLUGIN_CRASHED":
			return "plugin_disconnected"
		case "INTERNAL_ERROR":
			return "provider_error"
		}
	}
	return ""
}

// EvaluationDiagnosticClass labels an error for audit, without changing its eligibility.
// Provider kinds are opaque; codes are a fallback when no structured kind is supplied.
func EvaluationDiagnosticClass(err error) string {
	var kind interface{ ErrorKind() string }
	if errors.As(err, &kind) {
		if value := strings.TrimSpace(kind.ErrorKind()); value != "" {
			return value
		}
	}
	var code interface{ ErrorCode() string }
	if errors.As(err, &code) {
		if value := strings.TrimSpace(code.ErrorCode()); value != "" {
			return strings.ToLower(value)
		}
	}
	return "evaluation_error"
}
