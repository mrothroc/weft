package executor

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

// EnvironmentProblem describes a stop explicitly reported by an engine.
// Adapters must redact Detail before constructing this value.
type EnvironmentProblem struct {
	Kind   string
	Detail string
}

// EnvironmentProblemError carries the report in process without exposing detail in logs.
type EnvironmentProblemError struct{ Problem EnvironmentProblem }

func (*EnvironmentProblemError) Error() string { return EnvironmentProblemCode }

const (
	EnvironmentProblemCode        = "ENVIRONMENT_PROBLEM"
	EnvironmentProblemDetailLimit = 1024
	environmentProblemPrefix      = EnvironmentProblemCode + "/v1 "
)

// Valid checks the wire grammar. It cannot determine which values are secrets.
func (p EnvironmentProblem) Valid() bool {
	switch p.Kind {
	case "missing_input", "credential", "tool_failure", "other":
	default:
		return false
	}
	if len(p.Detail) > EnvironmentProblemDetailLimit || !utf8.ValidString(p.Detail) || strings.TrimSpace(p.Detail) == "" {
		return false
	}
	return !strings.ContainsFunc(p.Detail, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029'
	})
}

// FailureReason projects a safe report onto the existing plain Fail port.
func (p EnvironmentProblem) FailureReason() string {
	if !p.Valid() {
		return "invalid environment report"
	}
	return environmentProblemPrefix + p.Kind + " " + p.Detail
}

// EnvironmentProblemFromReason reads a committed Fail reason, never arbitrary
// diagnostic prose. Only the finalizer's validated recovery footer may follow it.
func EnvironmentProblemFromReason(reason string) (EnvironmentProblem, bool) {
	if !strings.HasPrefix(reason, environmentProblemPrefix) {
		return EnvironmentProblem{}, false
	}
	if strings.HasSuffix(reason, "\n") {
		base, _, err := ParseArtifactRecovery(reason)
		if err != nil {
			return EnvironmentProblem{}, false
		}
		reason = base
	}
	kind, detail, _ := strings.Cut(strings.TrimPrefix(reason, environmentProblemPrefix), " ")
	p := EnvironmentProblem{Kind: kind, Detail: detail}
	if !p.Valid() {
		return EnvironmentProblem{}, false
	}
	return p, true
}

// FinalizeEnvironmentProblem keeps a single failure delivery and the caller's
// cleanup policy. A malformed adapter value cannot publish its detail.
func (f *RunFinalizer) FinalizeEnvironmentProblem(ctx context.Context, p EnvironmentProblem, cleanupErrorsFatal bool) error {
	request := Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: p.FailureReason()}, CleanupErrorsFatal: cleanupErrorsFatal}
	if p.Valid() {
		request.Diagnostic = &FailureDiagnostic{Reason: EnvironmentProblemCode + "/" + p.Kind, Message: p.Detail}
		request.AcceptedResult = &HandledRunError{Reason: EnvironmentProblemCode}
	} else {
		request.AcceptedResult = &HandledRunError{Reason: EscalationReasonEngineCrash}
	}
	return f.Finalize(ctx, request)
}
