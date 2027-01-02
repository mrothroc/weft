package cliexec

import (
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/redaction"
)

// ObservedExitFailure classifies a drained engine stream before the generic
// exit status is allowed to emit success.
type ObservedExitFailure struct {
	Reason string
	Code   string
}

func (e *ObservedExitFailure) Error() string { return e.Code }

func (e *CLIExecutor) exitFailure(taskID string, diagnostic Diagnostic, result execproc.Result) iexecutor.FailedEvent {
	return e.formatExitFailure(taskID, diagnostic, result, nil)
}

// Mask complete streams before any retention cut can split a credential.
func redactExitFailure(result execproc.Result) execproc.Result {
	inventory, err := redaction.Environment(os.Environ())
	if err != nil {
		result.Stdout = ""
		result.Stderr = redaction.DiagnosticUnavailable
	} else {
		result.Stdout = strings.ToValidUTF8(inventory.ReplaceWithPolicy(result.Stdout), "?")
		result.Stderr = strings.ToValidUTF8(inventory.ReplaceWithPolicy(result.Stderr), "?")
	}
	return result
}

// BuildEngineExit assembles the retained EngineExitError for a drained nonzero
// exit and returns it alongside the redacted result it was built from. reason
// is the adapter's failure classification (ENGINE_CRASH when it has none), code
// the observed neutral evidence classification, and legacyRetry the retry
// classification. Streaming recipes share the same assembly with an optional classifier.
func BuildEngineExit(diagnostic Diagnostic, result execproc.Result, reason, code string, legacyRetry bool) (*executor.EngineExitError, execproc.Result) {
	return buildEngineExit(diagnostic, result, reason, code, legacyRetry, nil)
}

func buildEngineExit(diagnostic Diagnostic, result execproc.Result, reason, code string, legacyRetry bool, classify func(string, string) string) (*executor.EngineExitError, execproc.Result) {
	result = redactExitFailure(result)
	fullStderr := result.Stderr
	stderr, truncated := failureTail(fullStderr, executor.FailureMessageLimit)
	result.Stderr = strings.TrimSpace(stderr)
	if classify != nil {
		stdout, _ := failureTail(result.Stdout, executor.FailureMessageLimit)
		if class := classify(stdout, result.Stderr); class != "" {
			reason = class
		}
	}
	message := result.Stderr
	if reason == executor.EscalationReasonEngineCrash {
		var clipped bool
		message, clipped = crashMessage(result, code, warningsOnly(fullStderr))
		truncated = truncated || clipped
	}
	summary := fmt.Sprintf("%s exited with error: %v\nstderr: %s%s", diagnostic.Identity, diagnostic.Error(result.Err), result.Stderr, stdoutExcerptForFailure(result.Stdout))
	if code != "" {
		summary = code + ": " + summary
	}
	return &executor.EngineExitError{
		Diagnostic:  executor.FailureDiagnostic{Reason: reason, Message: message, MessageTruncated: truncated || result.StderrTruncated},
		Summary:     summary,
		LegacyRetry: legacyRetry,
		FailureCode: code,
	}, result
}

func (e *CLIExecutor) formatExitFailure(taskID string, diagnostic Diagnostic, result execproc.Result, observed *ObservedExitFailure) iexecutor.FailedEvent {
	reason := executor.EscalationReasonEngineCrash
	var code string
	if observed != nil {
		reason, code = observed.Reason, observed.Code
	}
	var classify func(string, string) string
	normalExit := observed == nil && result.ExitCode > 0
	if normalExit {
		classify = e.ClassifyExit
	}
	exit, redacted := buildEngineExit(diagnostic, result, reason, code, normalExit && classify == nil, classify)
	return iexecutor.FailedEvent{
		Action: iexecutor.ActionFailed, TaskID: taskID, Reason: exit.Summary, AttemptCount: 1,
		Evidence: BuildEvidence(redacted, diagnostic.Identity),
		Err:      exit,
	}
}

func failureTail(text string, limit int) (string, bool) {
	if limit <= 0 {
		return "", text != ""
	}
	if len(text) <= limit {
		return text, false
	}
	start := len(text) - limit
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:], true
}
