package gate

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestEvaluationTransportFailure(t *testing.T) {
	cause := errors.New("connection refused")
	err := fmt.Errorf("route: %w", &EvaluationError{Reason: "transport_failure", Err: cause})
	if got := ClassifyEvaluationError(context.Background(), err); got != "transport_failure" {
		t.Fatalf("reason %q", got)
	}
	if !errors.Is(err, cause) {
		t.Fatal("cause lost")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := ClassifyEvaluationError(ctx, err); got != "" {
		t.Fatalf("cancellation classified %q", got)
	}
	if got := ClassifyEvaluationError(context.Background(), errors.New("timeout")); got != "" {
		t.Fatalf("untyped error classified %q", got)
	}
}

type codedError string

func (e codedError) Error() string     { return string(e) }
func (e codedError) ErrorCode() string { return string(e) }

func TestEvaluationClassificationTable(t *testing.T) {
	for _, row := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "evaluation_deadline"},
		{codedError("TIMEOUT"), "evaluation_deadline"},
		{codedError("PLUGIN_CRASHED"), "plugin_disconnected"},
		{codedError("INTERNAL_ERROR"), "provider_error"},
		{codedError("INVALID_PARAMS"), ""}, {codedError("UNAUTHORIZED"), ""}, {codedError("FORBIDDEN"), ""},
		{codedError("NOT_FOUND"), ""}, {codedError("CONFLICT"), ""}, {codedError("UNKNOWN_GATE"), ""},
		{codedError("METHOD_NOT_FOUND"), ""}, {codedError("UNKNOWN_METHOD"), ""},
		{codedError("UNKNOWN"), ""}, {context.Canceled, ""},
	} {
		if got := ClassifyEvaluationError(context.Background(), fmt.Errorf("wrapped: %w", row.err)); got != row.want {
			t.Errorf("%v: got %q want %q", row.err, got, row.want)
		}
	}
	for _, reason := range []string{"provider_unavailable", "startup_failure", "plugin_disconnected", "provider_error", "provider_busy", "evaluation_deadline"} {
		if got := ClassifyEvaluationError(context.Background(), &EvaluationError{Reason: reason, Err: errors.New("cause")}); got != reason {
			t.Errorf("%s got %s", reason, got)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := ClassifyEvaluationError(ctx, codedError("INTERNAL_ERROR")); got != "" {
		t.Fatal(got)
	}
}

func TestEvaluationErrorNilSafety(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  *EvaluationError
		want string
	}{
		{"nil_receiver", nil, ""},
		{"nil_cause", &EvaluationError{Reason: "provider_unavailable"}, "provider_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
			if got := ClassifyEvaluationError(context.Background(), fmt.Errorf("wrapped: %w", tc.err)); got != tc.want {
				t.Fatalf("classification = %q, want %q", got, tc.want)
			}
		})
	}
}

type diagnosticError struct{ kind, code string }

func (e diagnosticError) Error() string     { return "diagnostic" }
func (e diagnosticError) ErrorKind() string { return e.kind }
func (e diagnosticError) ErrorCode() string { return e.code }
func TestEvaluationDiagnosticClass(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{diagnosticError{"malformed_evidence", "INVALID_PARAMS"}, "malformed_evidence"},
		{diagnosticError{"future_kind", "INVALID_PARAMS"}, "future_kind"},
		{diagnosticError{"  ", "INVALID_RESULT"}, "invalid_result"},
		{errors.New("arbitrary"), "evaluation_error"},
		{nil, "evaluation_error"},
	} {
		if got := EvaluationDiagnosticClass(fmt.Errorf("wrapped: %w", tc.cause)); got != tc.want {
			t.Errorf("class=%q want %q", got, tc.want)
		}
	}
}
