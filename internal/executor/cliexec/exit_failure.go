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

// redactExitFailure masks credentials across a drained result's streams and
// replaces stderr with its bounded, trimmed tail. It is the single redaction
// and tail policy shared by every recipe that retains an engine failure, so a
// credential that crosses the retention boundary is matched before it is cut.
func redactExitFailure(result execproc.Result) (execproc.Result, bool) {
	inventory, err := redaction.Environment(os.Environ())
	if err != nil {
		result.Stdout = ""
		result.Stderr = redaction.DiagnosticUnavailable
	} else {
		result.Stdout = strings.ToValidUTF8(inventory.ReplaceWithPolicy(result.Stdout), "?")
		result.Stderr = strings.ToValidUTF8(inventory.ReplaceWithPolicy(result.Stderr), "?")
	}
	stderr, truncated := failureTail(result.Stderr)
	result.Stderr = strings.TrimSpace(stderr)
	return result, truncated
}

// BuildEngineExit assembles the retained EngineExitError for a drained nonzero
// exit and returns it alongside the redacted result it was built from. reason
// is the adapter's failure classification (ENGINE_CRASH when it has none), code
// the observed neutral evidence classification, and legacyRetry the retry
// classification. The streaming CLIExecutor recipe and in-process adapters that
// map their own terminal result (codex) both call it, so run inspect sees the
// same retained diagnostic on either surface.
func BuildEngineExit(diagnostic Diagnostic, result execproc.Result, reason, code string, legacyRetry bool) (*executor.EngineExitError, execproc.Result) {
	result, truncated := redactExitFailure(result)
	summary := fmt.Sprintf("%s exited with error: %v\nstderr: %s%s", diagnostic.Identity, diagnostic.Error(result.Err), result.Stderr, stdoutExcerptForFailure(result.Stdout))
	if code != "" {
		summary = code + ": " + summary
	}
	return &executor.EngineExitError{
		Diagnostic:  executor.FailureDiagnostic{Reason: reason, Message: result.Stderr, MessageTruncated: truncated || result.StderrTruncated},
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
	exit, redacted := BuildEngineExit(diagnostic, result, reason, code, observed == nil && result.ExitCode > 0 && e.ClassifyExit == nil)
	if observed == nil && result.ExitCode > 0 && e.ClassifyExit != nil {
		stdout, _ := failureTail(redacted.Stdout)
		if class := e.ClassifyExit(stdout, redacted.Stderr); class != "" {
			exit.Diagnostic.Reason = class
		}
	}
	return iexecutor.FailedEvent{
		Action: iexecutor.ActionFailed, TaskID: taskID, Reason: exit.Summary, AttemptCount: 1,
		Evidence: BuildEvidence(redacted, diagnostic.Identity),
		Err:      exit,
	}
}

func failureTail(text string) (string, bool) {
	if len(text) <= executor.FailureMessageLimit {
		return text, false
	}
	start := len(text) - executor.FailureMessageLimit
	for !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:], true
}
