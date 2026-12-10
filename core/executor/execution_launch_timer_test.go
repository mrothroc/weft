package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestExecutionLaunchAttemptContextZeroIsUncapped(t *testing.T) {
	ctx, release := ExecutionLaunchAttemptContext(context.Background(), 0)
	defer release()
	armExecutionAttempt(ctx)
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("a non-positive timeout must leave the context uncapped")
	}
	if timeout, ok := ExecutionAttemptTimeout(ctx); !ok || timeout != 0 {
		t.Fatalf("attempt metadata = %v %v", timeout, ok)
	}
}

func TestExecutionLaunchAttemptContextStartsAtArm(t *testing.T) {
	ctx, release := ExecutionLaunchAttemptContext(context.Background(), 50*time.Millisecond)
	defer release()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("deadline reported before the engine launch")
	}
	if timeout, ok := ExecutionAttemptTimeout(ctx); !ok || timeout != 50*time.Millisecond {
		t.Fatalf("attempt metadata = %v %v", timeout, ok)
	}
	time.Sleep(100 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatalf("unarmed attempt expired: %v", ctx.Err())
	}
	armExecutionAttempt(ctx)
	deadline, ok := ctx.Deadline()
	if remaining := time.Until(deadline); !ok || remaining <= 0 || remaining > 50*time.Millisecond {
		t.Fatalf("armed deadline %v present=%v, want within (0, 50ms]", remaining, ok)
	}
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || !IsExecutionTimeout(context.Background(), ctx, ctx.Err()) {
		t.Fatalf("armed expiry = %v, want a contract execution timeout", ctx.Err())
	}
	release()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("a fired deadline must survive the release")
	}
}

func TestExecutionLaunchAttemptContextReportsEarlierParentDeadline(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ctx, release := ExecutionLaunchAttemptContext(parent, time.Hour)
	defer release()
	want, _ := parent.Deadline()
	if got, ok := ctx.Deadline(); !ok || !got.Equal(want) {
		t.Fatalf("unarmed deadline = %v %v, want the parent's %v", got, ok, want)
	}
	armExecutionAttempt(ctx)
	if got, ok := ctx.Deadline(); !ok || !got.Equal(want) {
		t.Fatalf("armed deadline = %v %v, want the earlier parent deadline %v", got, ok, want)
	}
}

func TestExecutionLaunchAttemptContextUsesTimeoutSourceAtArm(t *testing.T) {
	armed := 0
	fired := make(chan struct{})
	parent := execproc.WithTimeoutSource(context.Background(), func(time.Duration) <-chan struct{} { armed++; return fired })
	ctx, release := ExecutionLaunchAttemptContext(parent, time.Hour)
	defer release()
	if armed != 0 {
		t.Fatal("timer source consulted before the engine launch")
	}
	armExecutionAttempt(ctx)
	armExecutionAttempt(ctx)
	if armed != 1 {
		t.Fatalf("timer armed %d times, want once", armed)
	}
	close(fired)
	<-ctx.Done()
	if !IsExecutionTimeout(parent, ctx, ctx.Err()) {
		t.Fatalf("injected expiry = %v, want a contract execution timeout", ctx.Err())
	}
}

func TestExecutionLaunchAttemptContextDisarmStopsLaterExpiry(t *testing.T) {
	fired := make(chan struct{})
	armed := 0
	parent := execproc.WithTimeoutSource(context.Background(), func(time.Duration) <-chan struct{} { armed++; return fired })
	ctx, release := ExecutionLaunchAttemptContext(parent, time.Hour)
	defer release()
	armExecutionAttempt(ctx)
	disarmExecutionAttempt(ctx)
	close(fired)
	time.Sleep(50 * time.Millisecond)
	if err := ctx.Err(); err != nil {
		t.Fatalf("expiry after the engine returned was delivered: %v", err)
	}
	armExecutionAttempt(ctx)
	if armed != 1 || ctx.Err() != nil {
		t.Fatalf("a disarmed attempt re-armed: arms=%d err=%v", armed, ctx.Err())
	}
}

func TestExecutionLaunchAttemptContextParentCancelIsNotTimeout(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	ctx, release := ExecutionLaunchAttemptContext(parent, time.Hour)
	defer release()
	armExecutionAttempt(ctx)
	cancel()
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.Canceled) || IsExecutionTimeout(parent, ctx, ctx.Err()) {
		t.Fatalf("parent cancel = %v, must not be a contract timeout", ctx.Err())
	}
}
