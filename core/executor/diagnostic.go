package executor

import (
	"context"
	"wefthq.dev/weft/core/gitcompat"
)

type diagnosticSanitizerKey struct{}

// DiagnosticSanitizers separates direct publication from facts shared across
// callers. SharedProbe must use the strictest policy, without trusted roots.
type DiagnosticSanitizers struct {
	Publication func(string) string
	SharedProbe func(string) string
}

func WithDiagnosticSanitizers(ctx context.Context, policies DiagnosticSanitizers) context.Context {
	ctx = WithDiagnosticSanitizer(ctx, policies.Publication)
	return gitcompat.WithCacheDiagnosticSanitizer(ctx, policies.SharedProbe)
}

// WithDiagnosticSanitizer supplies the host's credential-aware policy without
// teaching core about credential inventory. It receives original command output.
func WithDiagnosticSanitizer(ctx context.Context, sanitize func(string) string) context.Context {
	return context.WithValue(ctx, diagnosticSanitizerKey{}, sanitize)
}
func commandDiagnostic(ctx context.Context, original string) string {
	if sanitize, ok := ctx.Value(diagnosticSanitizerKey{}).(func(string) string); ok && sanitize != nil {
		return sanitize(original)
	}
	return redactToken(original)
}

// SanitizeFinding masks the original field before any excerpt is made.
// A host without a publication policy cannot publish raw findings.
func SanitizeFinding(ctx context.Context, value string) string {
	if value == "" {
		return ""
	}
	if sanitize, ok := ctx.Value(diagnosticSanitizerKey{}).(func(string) string); ok && sanitize != nil {
		return sanitize(value)
	}
	return "[REDACTED]"
}
