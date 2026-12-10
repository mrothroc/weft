package redaction

import (
	"os"
	"strings"
)

const DiagnosticUnavailable = "Diagnostic unavailable: credential admission refused."

// NewDiagnosticStream is for unframed inherited child descriptors. Identifiable
// plugin diagnostics keep their existing exact Stream and do not use this mode.
func NewDiagnosticStream() (*Stream, error) {
	matcher, err := Environment(os.Environ())
	if err != nil {
		return nil, err
	}
	return NewStreamWithOptions(matcher, StreamOptions{Mode: SharedFragments, Patterns: true}), nil
}

// SanitizeDiagnostic plans masks on original bytes before errors or events add
// formatting, preserving diagnostic paths. Admission failure never authorizes
// returning the original text.
func SanitizeDiagnostic(original string) string {
	return sanitizeDiagnostic(original, StreamOptions{Mode: SharedFragments, Patterns: true})
}

// SanitizeDiagnosticWithRoots preserves only explicit trusted project paths.
func SanitizeDiagnosticWithRoots(original string, roots []string) string {
	return sanitizeDiagnostic(original, StreamOptions{Mode: SharedFragments, Patterns: true, Paths: true, TrustedRoots: roots})
}

// SanitizeDiagnosticForPublication aliases trusted roots after masking fields.
func SanitizeDiagnosticForPublication(original string, roots []string) string {
	return sanitizeDiagnostic(original, StreamOptions{Mode: SharedFragments, Patterns: true, Paths: true, TrustedRoots: roots, RootAliases: true})
}

// SanitizeDiagnosticForCache accepts no root capabilities. Its output is safe
// across callers and cannot retain a private suffix behind an earlier alias.
func SanitizeDiagnosticForCache(original string) string {
	return sanitizeDiagnostic(original, StreamOptions{Mode: SharedFragments, Patterns: true, Paths: true, CachePaths: true})
}

func sanitizeDiagnostic(original string, options StreamOptions) string {
	matcher, err := Environment(os.Environ())
	if err != nil {
		return DiagnosticUnavailable
	}
	stream := NewStreamWithOptions(matcher, options)
	// The caller supplies a complete diagnostic. A trailing partial window
	// cannot acquire bytes from a later read of this field.
	return strings.Join(append(stream.Push(original), stream.finish(false)...), "")
}
