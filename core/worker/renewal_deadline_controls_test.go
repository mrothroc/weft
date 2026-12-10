package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type renewalControlSource struct{ calls atomic.Int32 }

func (s *renewalControlSource) AckTask(context.Context, string) error { s.calls.Add(1); return nil }
func (s *renewalControlSource) Progress(context.Context, string, int, string) error {
	s.calls.Add(1)
	return nil
}
func (s *renewalControlSource) Complete(context.Context, string, executor.RunResult) error {
	s.calls.Add(1)
	return nil
}
func (s *renewalControlSource) Fail(context.Context, string, string) error {
	s.calls.Add(1)
	return nil
}
func (s *renewalControlSource) Escalate(context.Context, string, executor.EscalationEvent) error {
	s.calls.Add(1)
	return nil
}
func assertRenewalLossBlocksWrites(t *testing.T, c *renewalController, source *renewalControlSource) {
	t.Helper()
	guarded := guardTaskSource(source, c.handle)
	ctx := context.WithoutCancel(c.handle.Context())
	token := c.handle.binding.Lease.Token
	for name, call := range map[string]func() error{
		"ack":      func() error { return guarded.AckTask(ctx, token) },
		"progress": func() error { return guarded.Progress(ctx, token, 20, "late") },
		"complete": func() error { return guarded.Complete(ctx, token, executor.RunResult{}) },
		"fail":     func() error { return guarded.Fail(ctx, token, "late") },
		"escalate": func() error { return guarded.Escalate(ctx, token, executor.EscalationEvent{}) },
	} {
		if err := call(); !errors.Is(err, executor.ErrLeaseLost) {
			t.Errorf("%s admitted after loss: %v", name, err)
		}
	}
	if source.calls.Load() != 1 {
		t.Fatalf("write after loss: calls=%d want=1 positive control", source.calls.Load())
	}
}
func TestRenewalDefiniteLossPromptlyBlocksWrites(t *testing.T) {
	var calls atomic.Int32
	var c *renewalController
	var clock *initialRenewalClock
	provider := renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		if calls.Add(1) == 1 {
			now := clock.now()
			return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(2 * time.Second)}, nil
		}
		b := c.handle.binding
		return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{Lease: b.Lease, ExecutionID: b.ExecutionID, TaskID: b.TaskID, Reason: executor.LeaseLossOwnerMismatch}}
	})
	c, clock = initialRenewalController(t, 100*time.Millisecond, provider)
	if err := c.admit(2*time.Second, false); err != nil {
		t.Fatal(err)
	}
	source := &renewalControlSource{}
	if err := guardTaskSource(source, c.handle).Progress(c.handle.Context(), c.handle.binding.Lease.Token, 10, "ready"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.renew(false, false) }()
	var loss *executor.LeaseLostError
	if err := awaitRenewalResult(t, done); !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossOwnerMismatch {
		t.Fatalf("matching definite loss not prompt: %v", err)
	}
	if !clock.now().Before(c.deadline) || c.handle.Context().Err() == nil {
		t.Fatal("definite loss did not cancel with TTL remaining")
	}
	assertRenewalLossBlocksWrites(t, c, source)
	_ = c.renew(false, false)
	if calls.Load() != 2 {
		t.Fatalf("retry after definite loss: calls=%d", calls.Load())
	}
}
func TestRenewalPendingWatchdogExpiresAndBlocksWrites(t *testing.T) {
	var calls atomic.Int32
	var clock *initialRenewalClock
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(release)
	c, got := initialRenewalController(t, 100*time.Millisecond, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		if calls.Add(1) == 2 {
			close(entered)
			<-release
			defer close(returned)
		}
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(2 * time.Second)}, nil
	}))
	clock = got
	controlled := installRenewalDeadlineClock(c, clock)
	var expire func()
	c.schedule = func(_ time.Duration, f func()) renewalTimer { expire = f; return renewalManualTimer{} }
	if err := c.admit(2*time.Second, false); err != nil {
		t.Fatal(err)
	}
	<-controlled.contexts
	source := &renewalControlSource{}
	if err := guardTaskSource(source, c.handle).Progress(c.handle.Context(), c.handle.binding.Lease.Token, 10, "ready"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.renew(false, false) }()
	waitRenewalSignal(t, entered, "rolling renewal not entered")
	clock.advance(c.deadline.Sub(clock.now()))
	expire()
	var loss *executor.LeaseLostError
	if err := awaitRenewalResult(t, done); !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("watchdog did not revoke as expired: %v", err)
	}
	assertRenewalLossBlocksWrites(t, c, source)
	_ = c.renew(false, false)
	if calls.Load() != 2 {
		t.Fatalf("expired pending call replaced: calls=%d", calls.Load())
	}
	// Release after all loss assertions; the success cannot revive this grant.
	release <- struct{}{}
	waitRenewalSignal(t, returned, "late provider did not return")
	if c.handle.Active() {
		t.Fatal("late provider revived expired grant")
	}
}

func TestRenewalRequestDeadlineExpiresBeforeWatchdog(t *testing.T) {
	var calls atomic.Int32
	var clock *initialRenewalClock
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	c, got := initialRenewalController(t, 100*time.Millisecond, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		if calls.Add(1) == 2 {
			close(entered)
			<-release
		}
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(2 * time.Second)}, nil
	}))
	clock = got
	controlled := installRenewalDeadlineClock(c, clock)
	var expire func()
	c.schedule = func(_ time.Duration, callback func()) renewalTimer { expire = callback; return renewalManualTimer{} }
	if err := c.admit(2*time.Second, false); err != nil {
		t.Fatal(err)
	}
	<-controlled.contexts
	done := make(chan error, 1)
	go func() { done <- c.renew(false, false) }()
	<-controlled.contexts
	waitRenewalSignal(t, entered, "provider not pending at deadline")
	controlled.advance(c.deadline.Sub(clock.now()))
	var loss *executor.LeaseLostError
	if err := awaitRenewalResult(t, done); !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("request deadline fabricated unavailable loss: %v", err)
	}
	expire()
	if calls.Load() != 2 {
		t.Fatal("deadline replaced unfinished provider")
	}
}
func TestRenewalInsufficientBackoffReleasesCampaign(t *testing.T) {
	var c *renewalController
	var clock *initialRenewalClock
	var calls atomic.Int32
	provider := renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		now := clock.now()
		if calls.Add(1) == 2 {
			clock.advance(c.deadline.Sub(now) - time.Millisecond)
			return LeaseRenewal{}, &executor.RenewalTransientError{Binding: c.handle.binding, Category: "store_busy", Phase: "renewal_update"}
		}
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(2 * time.Second)}, nil
	})
	c, clock = initialRenewalController(t, 100*time.Millisecond, provider)
	controlled := installRenewalDeadlineClock(c, clock)
	var expire func()
	watchdog := &settlementWatchdog{}
	c.schedule = func(_ time.Duration, callback func()) renewalTimer { expire = callback; return watchdog }
	if err := c.admit(2*time.Second, false); err != nil {
		t.Fatal(err)
	}
	<-controlled.contexts
	epoch, deadline := c.epoch, c.deadline
	done := make(chan error, 1)
	go func() { done <- c.renew(false, false) }()
	if err := awaitRenewalResult(t, done); err != nil {
		t.Fatalf("backoff shortage revoked before expiry: %v", err)
	}
	<-controlled.contexts
	c.handle.mu.Lock()
	pending := c.handle.attemptDone
	c.handle.mu.Unlock()
	if c.handle.LossError() != nil || calls.Load() != 2 || pending != nil || c.epoch != epoch || !c.deadline.Equal(deadline) || watchdog.stopped.Load() {
		t.Fatal("backoff shortage retained attempt, changed authority, stopped watchdog or retried")
	}
	controlled.advance(time.Millisecond)
	expire()
	var loss *executor.LeaseLostError
	if !errors.As(c.handle.LossError(), &loss) || loss.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("backoff shortage lost watchdog expiry: %v", c.handle.LossError())
	}
	if err := c.renew(false, false); !errors.Is(err, executor.ErrLeaseLost) || calls.Load() != 2 {
		t.Fatal("expiry started another campaign")
	}
}
