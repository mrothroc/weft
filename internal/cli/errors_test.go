package cli

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestNavigationalError_Error(t *testing.T) {
	inner := fmt.Errorf("something went wrong")
	navErr := &NavigationalError{
		Err:        inner,
		Suggestion: "weft tasks list",
	}

	msg := navErr.Error()
	if !strings.Contains(msg, "something went wrong") {
		t.Errorf("expected error message to contain original error, got: %s", msg)
	}
	if !strings.Contains(msg, "Try: weft tasks list") {
		t.Errorf("expected error message to contain suggestion with 'Try:' prefix, got: %s", msg)
	}
}

func TestNavigationalError_Unwrap(t *testing.T) {
	inner := fmt.Errorf("wrapped: %w", errors.New("root cause"))
	navErr := &NavigationalError{
		Err:        inner,
		Suggestion: "weft auth login",
	}

	if !errors.Is(navErr, navErr.Err) {
		t.Error("errors.Is should match the inner error through Unwrap")
	}

	// Verify Unwrap returns the inner error directly
	if navErr.Unwrap() != inner {
		t.Error("Unwrap should return the inner error")
	}
}

func TestNavigationalError_ErrorsAs(t *testing.T) {
	inner := fmt.Errorf("task not found")
	wrapped := WrapWithSuggestion(inner, "weft tasks list")

	var navErr *NavigationalError
	if !errors.As(wrapped, &navErr) {
		t.Fatal("errors.As should extract NavigationalError")
	}
	if navErr.Suggestion != "weft tasks list" {
		t.Errorf("expected suggestion 'weft tasks list', got: %s", navErr.Suggestion)
	}
}

func TestNotFoundErr(t *testing.T) {
	err := NotFoundErr("task", "12345", "weft tasks list --project-id <project-id>")

	msg := err.Error()

	// Must include entity name
	if !strings.Contains(msg, "task") {
		t.Errorf("expected entity name 'task' in error, got: %s", msg)
	}
	// Must include ID
	if !strings.Contains(msg, "12345") {
		t.Errorf("expected ID '12345' in error, got: %s", msg)
	}
	// Must include suggestion command
	if !strings.Contains(msg, "Try: weft tasks list --project-id <project-id>") {
		t.Errorf("expected suggestion command in error, got: %s", msg)
	}

	// Should be a NavigationalError
	var navErr *NavigationalError
	if !errors.As(err, &navErr) {
		t.Fatal("NotFoundErr should return a NavigationalError")
	}
}

func TestValidationErr(t *testing.T) {
	err := ValidationErr("--name", "weft tasks create --name <name> --project-id <project-id>")

	msg := err.Error()

	// Must include field name
	if !strings.Contains(msg, "--name") {
		t.Errorf("expected field name '--name' in error, got: %s", msg)
	}
	// Must include "required"
	if !strings.Contains(msg, "required") {
		t.Errorf("expected 'required' in error, got: %s", msg)
	}
	// Must include suggestion
	if !strings.Contains(msg, "Try:") {
		t.Errorf("expected 'Try:' in error, got: %s", msg)
	}

	var navErr *NavigationalError
	if !errors.As(err, &navErr) {
		t.Fatal("ValidationErr should return a NavigationalError")
	}
}

func TestAuthRequiredErr(t *testing.T) {
	err := AuthRequiredErr()

	msg := err.Error()

	if !strings.Contains(msg, "authentication required") {
		t.Errorf("expected 'authentication required' in error, got: %s", msg)
	}
	if !strings.Contains(msg, "Try: weft auth login") {
		t.Errorf("expected 'Try: weft auth login' in error, got: %s", msg)
	}

	var navErr *NavigationalError
	if !errors.As(err, &navErr) {
		t.Fatal("AuthRequiredErr should return a NavigationalError")
	}
}

func TestWrapWithSuggestion(t *testing.T) {
	inner := fmt.Errorf("something failed")
	err := WrapWithSuggestion(inner, "weft help")

	msg := err.Error()
	if !strings.Contains(msg, "something failed") {
		t.Errorf("expected original error in message, got: %s", msg)
	}
	if !strings.Contains(msg, "Try: weft help") {
		t.Errorf("expected suggestion in message, got: %s", msg)
	}

	// Unwrap should reach the inner error
	if !errors.Is(err, inner) {
		t.Error("WrapWithSuggestion should preserve error chain via Unwrap")
	}
}

func TestNavigationalError_NilErr(t *testing.T) {
	// Edge case: nil inner error should not panic
	navErr := &NavigationalError{
		Err:        nil,
		Suggestion: "weft help",
	}
	msg := navErr.Error()
	if !strings.Contains(msg, "Try: weft help") {
		t.Errorf("expected suggestion even with nil error, got: %s", msg)
	}
}
