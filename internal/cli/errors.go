package cli

import (
	"fmt"
	"strings"
)

// NavigationalError is an error that includes a concrete command suggestion
// to help the user recover. It wraps the original error and supports the
// standard errors.Is/errors.As unwrapping chain.
type NavigationalError struct {
	Err        error  // the underlying error
	Suggestion string // concrete command to try (e.g. "weft tasks list")
}

// Error formats the error with a "Try:" suggestion on the next line.
func (e *NavigationalError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("Try: %s", e.Suggestion)
	}
	return fmt.Sprintf("%s\nTry: %s", e.Err, e.Suggestion)
}

// Unwrap returns the underlying error, enabling errors.Is and errors.As.
func (e *NavigationalError) Unwrap() error {
	return e.Err
}

// NotFoundErr returns a NavigationalError for a missing entity, including the
// entity type, its ID, and a list command to help the user find valid IDs.
func NotFoundErr(entity, id, listCmd string) error {
	return &NavigationalError{
		Err:        fmt.Errorf("%s %q not found", entity, id),
		Suggestion: listCmd,
	}
}

// ValidationErr returns a NavigationalError for a missing or invalid field,
// with a hint showing the correct usage.
func ValidationErr(field, hint string) error {
	return &NavigationalError{
		Err:        fmt.Errorf("%s is required", field),
		Suggestion: hint,
	}
}

// AuthRequiredErr returns a NavigationalError directing the user to log in.
func AuthRequiredErr() error {
	return &NavigationalError{
		Err:        fmt.Errorf("authentication required"),
		Suggestion: "weft auth login",
	}
}

// containsHTTPStatus checks if an error message contains an HTTP status code
// pattern like "HTTP_404" or "HTTP_401". This handles errors from the plugin
// system where typed errors are lost across the stdio boundary and only the
// flattened error string survives — a defensive CLI-presentation consumer, not
// a producer of wire codes.
func containsHTTPStatus(err error, code string) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "HTTP_"+code) // weft:allow-wire-detail defensive consumer of flattened cross-stdio error strings
}

// WrapWithSuggestion wraps an arbitrary error with a navigational suggestion.
func WrapWithSuggestion(err error, suggestion string) error {
	return &NavigationalError{
		Err:        err,
		Suggestion: suggestion,
	}
}
