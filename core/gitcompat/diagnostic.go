package gitcompat

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
)

type cacheDiagnosticSanitizerKey struct{}

// WithCacheDiagnosticSanitizer supplies a rootless publication policy. It must
// be safe for every cache consumer, independent of the initiating caller.
func WithCacheDiagnosticSanitizer(ctx context.Context, sanitize func(string) string) context.Context {
	return context.WithValue(ctx, cacheDiagnosticSanitizerKey{}, sanitize)
}

// DiagnosticError carries immutable-by-copy probe facts, never a raw Result or
// path-bearing launch error. The compatibility verdict remains its cause.
type DiagnosticError struct {
	Subcommand, ArgvClass           string
	Args                            []string
	ExitCode                        *int
	Status                          string
	Stderr                          string
	StderrTruncated, StderrComplete bool
	StderrWithheldReason            string
	cause                           error
}

func (e *DiagnosticError) Error() string {
	return e.cause.Error()
}
func (e *DiagnosticError) Unwrap() error { return e.cause }

func boundedProbeDiagnostic(text string) (string, bool) {
	text = strings.ToValidUTF8(text, "�")
	if len(text) <= 4096 {
		return text, false
	}
	end := 4096 - len("…")
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "…", true
}

func probeDiagnostic(ctx context.Context, result execproc.Result, cause error) error {
	if cause == nil {
		return nil
	}
	d := &DiagnosticError{Subcommand: "--version", ArgvClass: "compatibility_probe", Args: []string{"--version"}, StderrComplete: result.StderrComplete, StderrTruncated: result.StderrTruncated, cause: cause}
	switch result.Class {
	case execproc.Success, execproc.ExitError:
		if result.ExitCode >= 0 {
			code := result.ExitCode
			d.ExitCode = &code
			d.Status = "exited"
		} else {
			d.Status = "signaled"
		}
	case execproc.Timeout:
		d.Status = "deadline"
	case execproc.Cancelled:
		d.Status = "canceled"
	case execproc.StartError:
		d.Status = "start_failed"
	default:
		d.Status = "wait_failed"
	}
	sanitize, _ := ctx.Value(cacheDiagnosticSanitizerKey{}).(func(string) string)
	switch {
	case !result.StderrComplete:
		d.StderrWithheldReason = "capture_incomplete"
	case result.StderrTruncated:
		d.StderrWithheldReason = "capture_overflow"
	case sanitize == nil:
		d.StderrWithheldReason = "missing_strict_policy"
	default:
		safe := sanitize(result.Stderr)
		if strings.HasPrefix(safe, "Diagnostic unavailable:") {
			d.StderrWithheldReason = "policy_refused"
		} else {
			var shortened bool
			d.Stderr, shortened = boundedProbeDiagnostic(safe)
			d.StderrTruncated = d.StderrTruncated || shortened
		}
	}
	if d.StderrWithheldReason != "" {
		d.Stderr = "<stderr withheld: " + d.StderrWithheldReason + ">"
	}
	return d
}

func copyProbeDiagnostic(ctx context.Context, err error) error {
	d, ok := err.(*DiagnosticError)
	if !ok {
		return err
	}
	copy := *d
	copy.Args = append([]string(nil), d.Args...)
	if d.ExitCode != nil {
		code := *d.ExitCode
		copy.ExitCode = &code
	}
	var requirement *RequirementError
	if errors.As(d.cause, &requirement) {
		c := *requirement
		copy.cause = &c
	}
	if copy.StderrWithheldReason == "" {
		sanitize, _ := ctx.Value(cacheDiagnosticSanitizerKey{}).(func(string) string)
		if sanitize == nil {
			copy.StderrWithheldReason = "missing_strict_policy"
		} else {
			safe := sanitize(copy.Stderr)
			if strings.HasPrefix(safe, "Diagnostic unavailable:") {
				copy.StderrWithheldReason = "policy_refused"
			} else {
				var shortened bool
				copy.Stderr, shortened = boundedProbeDiagnostic(safe)
				copy.StderrTruncated = copy.StderrTruncated || shortened
			}
		}
		if copy.StderrWithheldReason != "" {
			copy.Stderr = "<stderr withheld: " + copy.StderrWithheldReason + ">"
		}
	}
	return &copy
}
