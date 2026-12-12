package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"wefthq.dev/weft/core/gate"
)

// Retry configuration for transient API errors (429, 529).
const (
	// DefaultTransientRetryMax is the maximum number of retry attempts for
	// transient errors (429 rate limit, 529 overloaded).
	DefaultTransientRetryMax = 3

	// DefaultTransientRetryBaseDelay is the initial backoff delay. Subsequent
	// retries double this value (exponential backoff: 5s, 10s, 20s).
	DefaultTransientRetryBaseDelay = 5 * time.Second
)

// defaultTransientPatterns are substrings in error messages / executor output
// that indicate a transient API error worth retrying. All patterns are
// pre-lowercased for efficient matching.
var defaultTransientPatterns = []string{
	"529",
	"overloaded",
	"429",
	"rate limit",
	"too many requests",
	"resource_exhausted",
}

// TransientPatterns is the active set of transient error patterns. It defaults
// to defaultTransientPatterns but can be replaced to adapt to different
// provider error messages.
//
// This is intentionally a package-level global for simplicity and to allow
// test overridability without requiring dependency injection plumbing.
var TransientPatterns = defaultTransientPatterns

// maxTransientScanBytes limits how much of the executor output is scanned
// for transient error patterns, avoiding large allocations for big outputs.
// 4KB is sufficient for all known engine error formats — transient error
// indicators (429/529/rate-limit messages) appear in the final few lines
// of output, well within this window.
const maxTransientScanBytes = 4096

// engineExecFunc is the function signature for engine execution, used by
// retryTransient to wrap the engine's Execute call.
type engineExecFunc func(ctx context.Context) (gate.StageOutput, error)

// IsTransientError returns true if the error message or executor output
// contains patterns indicating a transient API error (429/529).
//
// The strings.ToLower call on each invocation is acceptable: this function is
// called at most once per retry attempt (not in a hot loop), so the allocation
// cost is negligible.
func IsTransientError(err error, output string) bool {
	if ProcessObservationFailure(err) != nil {
		return false
	}
	// Build the combined string once, lowercased.
	// Only scan the last maxTransientScanBytes of output to avoid
	// lowercasing large logs (100KB+).
	var combined string
	if err != nil {
		combined = strings.ToLower(err.Error())
	}
	if output != "" {
		tail := output
		if len(tail) > maxTransientScanBytes {
			tail = tail[len(tail)-maxTransientScanBytes:]
		}
		combined += " " + strings.ToLower(tail)
	}
	for _, pattern := range TransientPatterns {
		if containsTransientPattern(combined, pattern) {
			return true
		}
	}
	return false
}

// isASCIIDigit reports whether b is an ASCII decimal digit.
func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

// isAlphanumericByte reports whether b is an ASCII letter or decimal digit.
// Used as the token boundary for numeric transient patterns.
func isAlphanumericByte(b byte) bool {
	return isASCIIDigit(b) || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// isAllASCIIDigits reports whether s is non-empty and every byte is an ASCII
// decimal digit.
func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isASCIIDigit(s[i]) {
			return false
		}
	}
	return true
}

// containsTransientPattern reports whether haystack contains pattern as a
// transient-error indicator.
//
// Textual patterns ("overloaded", "rate limit", ...) match as plain
// substrings. Purely-numeric patterns (HTTP status codes like "429"/"529")
// match only as a WHOLE TOKEN: the occurrence must not be flanked by an
// alphanumeric byte on either side. This prevents a class of false positives
// where a non-transient error string embeds a file path or ID whose random
// digits happen to contain the status code as a substring — e.g. a
// t.TempDir() suffix ".../EnqueueLeaseExecuteFail4291135106/..." contains
// "429", or a hex workspace id "weft-ws-a529b..." contains "529". Such a
// collision previously caused a deterministic exit-code failure to be
// misclassified as a transient API error and retried with exponential
// backoff. Real provider messages always bound the status code with
// whitespace or punctuation ("HTTP 429", "(529)", "status 429:"), so they
// still match under the token rule.
func containsTransientPattern(haystack, pattern string) bool {
	if !isAllASCIIDigits(pattern) {
		return strings.Contains(haystack, pattern)
	}
	from := 0
	for {
		idx := strings.Index(haystack[from:], pattern)
		if idx < 0 {
			return false
		}
		start := from + idx
		end := start + len(pattern)
		beforeOK := start == 0 || !isAlphanumericByte(haystack[start-1])
		afterOK := end == len(haystack) || !isAlphanumericByte(haystack[end])
		if beforeOK && afterOK {
			return true
		}
		from = start + 1
	}
}

// getTransientRetryMax returns the effective max retry count.
func (r *RunnerRuntime) getTransientRetryMax() int {
	if r.transientRetryMax > 0 {
		return r.transientRetryMax
	}
	return DefaultTransientRetryMax
}

// getTransientBaseDelay returns the effective base backoff delay.
func (r *RunnerRuntime) getTransientBaseDelay() time.Duration {
	if r.transientBaseDelay > 0 {
		return r.transientBaseDelay
	}
	return DefaultTransientRetryBaseDelay
}

// errRetryAttemptExecutionTimeout marks a retried attempt that its own contract
// execution_timeout stopped. Only retryTransient can classify it, because only
// it holds that attempt's context; Run maps it to handleExecutionTimeout.
var errRetryAttemptExecutionTimeout = errors.New("retried attempt exceeded contract execution_timeout")

// retryTransient retries engine execution when the initial error is transient
// (429/529). The execFn parameter re-runs the engine's Execute call (with any
// revision context already injected into the TaskSpec).
// Returns the successful output and nil error on recovery, or the
// last error if retries are exhausted or a non-transient error is hit.
// If the original error is not transient, it is returned immediately.
func (r *RunnerRuntime) retryTransient(ctx context.Context, origErr error, output gate.StageOutput, execFn engineExecFunc) (gate.StageOutput, error) {
	if loss := CheckRunAuthority(ctx, origErr); loss != nil {
		return output, loss
	}
	if externalEffectError(origErr) {
		return output, origErr
	}
	if !IsTransientError(origErr, stageOutputString(output.Data)) {
		return output, origErr
	}

	maxRetries := r.getTransientRetryMax()
	baseDelay := r.getTransientBaseDelay()

	for retryAttempt := 1; retryAttempt <= maxRetries; retryAttempt++ {
		delay := BackoffDelay(baseDelay, retryAttempt)
		if err := ReportProgress(ctx, r.taskSource, r.lease.LeaseToken,
			NormalizeProgressPercent(r.lastProgressPct()),
			fmt.Sprintf("Retrying after API overloaded error (attempt %d/%d, waiting %s)", retryAttempt, maxRetries, delay)); err != nil {
			return output, err
		}
		slog.Warn("transient engine error, retrying",
			"attempt", retryAttempt, "max_retries", maxRetries,
			"delay", delay, "error", origErr)

		if err := r.retryWaitFunc(ctx, delay); err != nil {
			return output, err
		}

		if loss := CheckRunAuthority(ctx, nil); loss != nil {
			return output, loss
		}
		execCtx, retryCleanup := ExecutionLaunchAttemptContext(ctx, EffectiveExecutionTimeout(r.lease))

		var err error
		output, err = execFn(execCtx)
		if err == nil {
			err = execCtx.Err()
		}
		retryCleanup()
		if loss := CheckRunAuthority(ctx, err); loss != nil {
			return output, loss
		}

		if externalEffectError(err) {
			return output, err
		}
		if err == nil {
			return output, nil
		}
		if IsExecutionTimeout(ctx, execCtx, err) {
			return output, fmt.Errorf("%w: %w", errRetryAttemptExecutionTimeout, err)
		}
		if ProcessObservationFailure(err) != nil {
			return output, err
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return output, err
		}
		var problem *EnvironmentProblemError
		if errors.As(err, &problem) && problem != nil {
			return output, err
		}
		var escalation *EscalationError
		if errors.As(err, &escalation) && escalation != nil {
			return output, err
		}
		if !IsTransientError(err, stageOutputString(output.Data)) {
			return output, err
		}
		origErr = err // update for next iteration's log message
	}

	return output, origErr
}
