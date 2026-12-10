package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type renewalDeadlineContext struct {
	context.Context
	deadline time.Time
}

func (c renewalDeadlineContext) Deadline() (time.Time, bool) { return c.deadline, true }
func (c renewalDeadlineContext) Err() error {
	if errors.Is(context.Cause(c.Context), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

type renewalDeadlineEvent struct {
	deadline time.Time
	cancel   context.CancelCauseFunc
}
type renewalDeadlineClock struct {
	*initialRenewalClock
	mu       sync.Mutex
	events   []renewalDeadlineEvent
	contexts chan context.Context
}

func (c *renewalDeadlineClock) request(parent context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	child, cancel := context.WithCancelCause(parent)
	ctx := renewalDeadlineContext{child, deadline}
	c.mu.Lock()
	c.events = append(c.events, renewalDeadlineEvent{deadline, cancel})
	c.mu.Unlock()
	c.contexts <- ctx
	return ctx, func() { cancel(context.Canceled) }
}
func (c *renewalDeadlineClock) advance(d time.Duration) {
	c.initialRenewalClock.advance(d)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, event := range c.events {
		if !c.now().Before(event.deadline) {
			event.cancel(context.DeadlineExceeded)
		}
	}
}
func installRenewalDeadlineClock(c *renewalController, clock *initialRenewalClock) *renewalDeadlineClock {
	clock.nanos.Store(time.Now().UnixNano())
	controlled := &renewalDeadlineClock{initialRenewalClock: clock, contexts: make(chan context.Context, 16)}
	c.requestContext = controlled.request
	return controlled
}
func awaitRenewalResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("renewal campaign did not finish")
		return nil
	}
}
func TestRenewalPublicationPastCadenceRetriesTransient(t *testing.T) {
	var calls atomic.Int32
	var publication atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var c *renewalController
	var clock *initialRenewalClock
	provider := renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		n := calls.Add(1)
		at := clock.now()
		if n == 2 {
			publication.Store(true)
			return LeaseRenewal{}, &executor.RenewalTransientError{Binding: c.handle.binding, Category: "deadline_exceeded", Phase: "renewal_update", Err: context.DeadlineExceeded}
		}
		if n > 2 {
			clock.advance(200 * time.Millisecond)
		}
		return LeaseRenewal{Lease: ref, ServerTime: at, ExpiresAt: at.Add(2 * time.Second)}, nil
	})
	c, clock = initialRenewalController(t, 100*time.Millisecond, provider)
	controlled := installRenewalDeadlineClock(c, clock)
	c.now = func() time.Time {
		if publication.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return clock.now()
	}
	if err := c.admit(2*time.Second, false); err != nil {
		t.Fatal(err)
	}
	<-controlled.contexts
	before, deadline := c.epoch, c.deadline
	controlled.advance(100 * time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- c.renew(false, false) }()
	rpc := <-controlled.contexts
	waitRenewalSignal(t, entered, "provider reply did not reach publication barrier")
	controlled.advance(200 * time.Millisecond)
	if rpc.Err() != nil {
		err := awaitRenewalResult(t, done)
		t.Fatalf("reply publication past cadence revoked confirmed grant with %s TTL remaining: %v", deadline.Sub(clock.now()), err)
	}
	if loss := c.handle.LossError(); loss != nil {
		t.Fatalf("pending publication lost lease: %v", loss)
	}
	if calls.Load() != 2 {
		t.Fatalf("pending provider was replaced: calls=%d", calls.Load())
	}
	unblock()
	if err := awaitRenewalResult(t, done); err != nil {
		t.Fatalf("transient reply with TTL slack revoked grant: %v", err)
	}
	if calls.Load() != 3 || c.epoch != before+1 || c.handle.LossError() != nil {
		t.Fatalf("transient reply was not retried once without loss: calls=%d epoch=%d loss=%v", calls.Load(), c.epoch, c.handle.LossError())
	}
}
func TestRenewalTransientThenSlowSuccessPastCadence(t *testing.T) {
	var calls atomic.Int32
	var c *renewalController
	var clock *initialRenewalClock
	provider := renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		n := calls.Add(1)
		at := clock.now()
		if n > 1 {
			clock.advance(200 * time.Millisecond)
		}
		if n == 2 {
			return LeaseRenewal{}, &executor.RenewalTransientError{Binding: c.handle.binding, Category: "store_busy", Phase: "renewal_update"}
		}
		return LeaseRenewal{Lease: ref, ServerTime: at, ExpiresAt: at.Add(5 * time.Second)}, nil
	})
	c, clock = initialRenewalController(t, 100*time.Millisecond, provider)
	if err := c.admit(5*time.Second, false); err != nil {
		t.Fatal(err)
	}
	err := c.renew(false, false)
	if err != nil || c.handle.LossError() != nil || calls.Load() != 3 {
		t.Fatalf("slow success after transient revoked grant with TTL remaining: err=%v loss=%v calls=%d want=3", err, c.handle.LossError(), calls.Load())
	}
}
func TestRenewalSlowSuccessPastCadence(t *testing.T) {
	var calls atomic.Int32
	var clock *initialRenewalClock
	c, got := initialRenewalController(t, 100*time.Millisecond, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		start := clock.now()
		if calls.Add(1) > 1 {
			clock.advance(200 * time.Millisecond)
		}
		return LeaseRenewal{Lease: ref, ServerTime: start, ExpiresAt: start.Add(5 * time.Second)}, nil
	}))
	clock = got
	if err := c.admit(5*time.Second, false); err != nil {
		t.Fatal(err)
	}
	start := clock.now()
	if err := c.renew(false, false); err != nil {
		t.Fatalf("slow successful renewal lost confirmed grant: %v", err)
	}
	if calls.Load() != 2 || !c.deadline.Equal(start.Add(4950*time.Millisecond)) {
		t.Fatalf("slow success retried or reanchored authority: calls=%d deadline=%v", calls.Load(), c.deadline)
	}
}
