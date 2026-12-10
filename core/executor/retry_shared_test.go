package executor

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBackoffDelay_Bounds(t *testing.T) {
	baseDelay := 10 * time.Second

	for attempt := 1; attempt <= 4; attempt++ {
		minDelay := baseDelay * time.Duration(1<<(attempt-1))
		maxDelay := minDelay + minDelay/2

		for sample := 0; sample < 10; sample++ {
			delay := BackoffDelay(baseDelay, attempt)
			if delay < minDelay {
				t.Fatalf("attempt %d sample %d: delay %s < min %s", attempt, sample, delay, minDelay)
			}
			if delay > maxDelay {
				t.Fatalf("attempt %d sample %d: delay %s > max %s", attempt, sample, delay, maxDelay)
			}
		}
	}
}

func TestWaitForRetryBackoff_ZeroDelay(t *testing.T) {
	ctx := context.Background()
	if err := WaitForRetryBackoff(ctx, 0); err != nil {
		t.Fatalf("zero delay returned error: %v", err)
	}
	if err := WaitForRetryBackoff(ctx, -time.Second); err != nil {
		t.Fatalf("negative delay returned error: %v", err)
	}

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WaitForRetryBackoff(cancelledCtx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("zero delay with cancelled context = %v, want %v", err, context.Canceled)
	}
}

func TestWaitForRetryBackoff_CancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)

	start := time.Now()
	err := WaitForRetryBackoff(ctx, 250*time.Millisecond)
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
	if elapsed >= 125*time.Millisecond {
		t.Fatalf("expected cancellation before full delay, elapsed=%s", elapsed)
	}
}

func TestWaitForRetryBackoff_Elapses(t *testing.T) {
	if err := WaitForRetryBackoff(context.Background(), 5*time.Millisecond); err != nil {
		t.Fatalf("expected nil after elapsed delay, got %v", err)
	}
}
