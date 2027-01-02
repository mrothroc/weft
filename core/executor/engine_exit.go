package executor

import (
	"context"
	"strings"
)

// RepeatedStageCrash stops recovery when the same stage crashes on the same input.
const RepeatedStageCrash = "STAGE_ENGINE_CRASH_REPEATED"

const EngineRateLimited = "ENGINE_RATE_LIMITED"

// EngineUnauthenticated is an engine exit the adapter attributes to its model
// provider credential: none is configured, or the provider rejected it. It is
// an operator configuration problem, not a crash, and a redispatch without a
// login fails the same way.
const EngineUnauthenticated = "ENGINE_UNAUTHENTICATED"

// EngineExitError carries the adapter's classification and redacted diagnostic.
// Summary is available to the legacy retry heuristic and direct error consumers.
type EngineExitError struct {
	Diagnostic  FailureDiagnostic
	Summary     string
	LegacyRetry bool
	// FailureCode is the neutral evidence classification, when observed.
	FailureCode string
}

func (e *EngineExitError) Error() string {
	if e.LegacyRetry {
		return e.Summary
	}
	if e.FailureCode != "" {
		return e.FailureCode
	}
	return e.Diagnostic.Reason
}

func IsEngineExitReason(reason string) bool {
	return reason == RepeatedStageCrash || reason == EscalationReasonEngineCrash || reason == EngineRateLimited || reason == EngineUnauthenticated
}

const engineExitTailLabel = ": stderr_tail"
const engineExitTailTruncated = " (truncated)"

// EngineExitDiagnosticFromReason reads the projection written through legacy
// Fail ports. Older free-form failure reasons have no diagnostic projection.
func EngineExitDiagnosticFromReason(reason string) *FailureDiagnostic {
	reason, _, _ = ParseArtifactRecovery(reason)
	code, tail, ok := strings.Cut(reason, engineExitTailLabel)
	if !ok || !IsEngineExitReason(code) {
		return nil
	}
	tail, truncated := strings.CutPrefix(tail, engineExitTailTruncated)
	message, present := strings.CutPrefix(tail, ": ")
	if !present && tail != "" {
		return nil
	}
	message, clipped := NormalizeFailureMessage(message)
	return &FailureDiagnostic{Reason: code, Message: message, MessageTruncated: truncated || clipped}
}

// FinalizeEngineExit projects the same sanitized tail to legacy Fail reporters,
// the terminal event and any staged run-state record.
func (f *RunFinalizer) FinalizeEngineExit(ctx context.Context, exit *EngineExitError, cleanupErrorsFatal bool) error {
	diagnostic := exit.Diagnostic
	if exit.FailureCode != "" {
		if diagnostic.Message == "" {
			diagnostic.Message = exit.FailureCode
		} else {
			diagnostic.Message = exit.FailureCode + ": " + diagnostic.Message
		}
	}
	var truncated bool
	diagnostic.Message, truncated = NormalizeFailureMessage(diagnostic.Message)
	diagnostic.MessageTruncated = diagnostic.MessageTruncated || truncated
	reason := diagnostic.Reason + engineExitTailLabel
	if diagnostic.MessageTruncated {
		reason += engineExitTailTruncated
	}
	if diagnostic.Message != "" {
		reason += ": " + diagnostic.Message
	}
	return f.Finalize(ctx, Finalization{
		Diagnostic:         &diagnostic,
		Payload:            TerminalPayload{Kind: TerminalReportFail, Reason: reason},
		AcceptedResult:     &HandledRunError{Reason: diagnostic.Reason},
		CleanupErrorsFatal: cleanupErrorsFatal,
	})
}
