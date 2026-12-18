package executor

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"time"

	"wefthq.dev/weft/core/gate"
)

// IsGateTimeout is a pure timeout-vs-parent-cancel classifier shared by
// RunnerRuntime and core/worker. A gate-specific timeout with a live parent is
// retryable; parent cancellation is not.
func IsGateTimeout(parentCtx context.Context, err error) bool {
	if err == nil {
		return false
	}
	// If the parent context is done, this is a worker-level cancellation,
	// not a gate-specific timeout.
	if parentCtx.Err() != nil || errors.Is(err, gate.ErrEvaluationBudgetExhausted) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "timeout")
}

// BackoffDelay returns an exponential backoff delay with up to 50% jitter.
func BackoffDelay(baseDelay time.Duration, retryAttempt int) time.Duration {
	base := baseDelay * time.Duration(1<<(retryAttempt-1))
	jitter := time.Duration(float64(base) * rand.Float64() * 0.5)
	return base + jitter
}

// WaitForRetryBackoff waits for delay or returns early if ctx is cancelled.
func WaitForRetryBackoff(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
