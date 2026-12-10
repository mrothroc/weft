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

func TestRenewalSettlementCancelsPendingRequest(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		name := "beginTerminal"
		if prepared {
			name = "Prepare"
		}
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			var clock *initialRenewalClock
			entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
			c, got := initialRenewalController(t, 100*time.Millisecond, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				if calls.Add(1) == 2 {
					close(entered)
					<-release
					defer close(returned)
				}
				now := clock.now()
				return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Minute)}, nil
			}))
			clock = got
			controlled := installRenewalDeadlineClock(c, clock)
			watchdog := &settlementWatchdog{}
			c.schedule = func(time.Duration, func()) renewalTimer { return watchdog }
			if err := c.admit(5*time.Minute, false); err != nil {
				t.Fatal(err)
			}
			<-controlled.contexts
			c.handle.renewal = c
			joined := make(chan struct{}, 2)
			c.handle.joinStarted = joined
			c.handle.joinDeadlineSignal = make(chan time.Time)
			renewed := make(chan error, 1)
			go func() { renewed <- c.renew(false, false) }()
			rpc := <-controlled.contexts
			waitRenewalSignal(t, entered, "pending renewal not entered")
			source := newSettlementControlSource(c.handle)
			defer source.unblock()
			guarded := guardTaskSource(source, c.handle)
			terminal := make(chan error, 1)
			go func() {
				ctx := c.handle.Context()
				if prepared {
					d, err := c.handle.Prepare(ctx, executor.PreparedOutcome{Binding: c.handle.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(executor.TerminalDrainBudget))
					if err != nil {
						terminal <- err
						return
					}
					ctx = d.Context()
				}
				terminal <- guarded.Complete(ctx, c.handle.binding.Lease.Token, executor.RunResult{})
			}()
			defer func() {
				c.handle.Retire()
				close(release)
				waitRenewalSignal(t, returned, "abandoned provider did not drain")
			}()
			waitRenewalSignal(t, joined, "terminal settlement did not begin")
			waitRenewalSignal(t, rpc.Done(), "settlement did not cancel pending renewal request before drain budget")
			if err := awaitRenewalResult(t, renewed); err != nil {
				t.Fatalf("settlement fabricated renewal loss: %v", err)
			}
			waitRenewalSignal(t, source.entered, "terminal join did not finish before drain budget")
			if watchdog.stopped.Load() || c.handle.LossError() != nil || calls.Load() != 2 {
				t.Fatal("abandonment stopped watchdog, lost authority or retried")
			}
			source.unblock()
			if err := awaitRenewalResult(t, terminal); err != nil {
				t.Fatalf("healthy settlement withheld terminal: %v", err)
			}
			if source.calls.Load() != 1 || c.handle.LossError() != nil {
				t.Fatalf("terminal not delivered without loss: reports=%d loss=%v", source.calls.Load(), c.handle.LossError())
			}
			select {
			case <-returned:
				t.Fatal("report waited for provider return")
			default:
			}
			_ = c.renew(false, false)
			if calls.Load() != 2 {
				t.Fatalf("settlement replaced abandoned provider: calls=%d", calls.Load())
			}
		})
	}
}

func TestRenewalControllerSettlementAbandonsPendingRequest(t *testing.T) {
	for _, result := range []string{"success", "canceled", "unavailable", "definite_loss", "definite_unavailable"} {
		t.Run(result, func(t *testing.T) {
			var calls atomic.Int32
			var late atomic.Bool
			var clock *initialRenewalClock
			var c *renewalController
			entered, release, published := make(chan struct{}), make(chan struct{}), make(chan struct{})
			provider := renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				if calls.Add(1) == 2 {
					close(entered)
					<-release
					late.Store(true)
					switch result {
					case "canceled":
						return LeaseRenewal{}, ctx.Err()
					case "unavailable", "definite_loss", "definite_unavailable":
						b := c.handle.binding
						reason := executor.LeaseLossRenewalUnavailable
						if result == "definite_loss" {
							reason = executor.LeaseLossNotFound
						}
						cause := context.Cause(ctx)
						if result == "definite_unavailable" {
							cause = errors.New("provider authority refused renewal")
						}
						return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{Lease: b.Lease, ExecutionID: b.ExecutionID, TaskID: b.TaskID, Reason: reason}, Err: cause}
					}
				}
				now := clock.now()
				return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Minute)}, nil
			})
			c, clock = initialRenewalController(t, 100*time.Millisecond, provider)
			controlled := installRenewalDeadlineClock(c, clock)
			c.now = func() time.Time {
				if late.CompareAndSwap(true, false) {
					close(published)
				}
				return clock.now()
			}
			settlement := make(chan struct{})
			c.settlement = settlement
			if err := c.admit(5*time.Minute, false); err != nil {
				t.Fatal(err)
			}
			<-controlled.contexts
			before, deadline := c.epoch, c.deadline
			done := make(chan error, 1)
			go func() { done <- c.renew(false, false) }()
			rpc := <-controlled.contexts
			waitRenewalSignal(t, entered, "provider not pending")
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer func() { unblock(); waitRenewalSignal(t, published, "late reply not published") }()
			// Isolate controller cancellation; real settlement is tested separately.
			c.handle.mu.Lock()
			c.handle.state = leaseSettling
			close(settlement)
			c.handle.mu.Unlock()
			waitRenewalSignal(t, rpc.Done(), "controller ignored settlement signal")
			if err := awaitRenewalResult(t, done); err != nil {
				t.Fatalf("abandoned request became loss: %v", err)
			}
			if c.handle.LossError() != nil || c.epoch != before || !c.deadline.Equal(deadline) {
				t.Fatal("abandonment changed confirmed authority")
			}
			_ = c.renew(false, false)
			if calls.Load() != 2 {
				t.Fatal("settlement replaced unfinished provider")
			}
			unblock()
			waitRenewalSignal(t, published, "abandoned provider not observed")
			var loss *executor.LeaseLostError
			if result == "definite_loss" || result == "definite_unavailable" {
				reason := executor.LeaseLossNotFound
				if result == "definite_unavailable" {
					reason = executor.LeaseLossRenewalUnavailable
				}
				if !errors.As(c.handle.LossError(), &loss) || loss.Loss.Reason != reason {
					t.Fatalf("late definite loss discarded: %v", c.handle.LossError())
				}
				source := &renewalControlSource{}
				guarded := guardTaskSource(source, c.handle)
				if err := guarded.Complete(context.WithoutCancel(c.handle.Context()), c.handle.binding.Lease.Token, executor.RunResult{}); !errors.Is(err, executor.ErrLeaseLost) || source.calls.Load() != 0 {
					t.Fatalf("terminal write after late loss: err=%v calls=%d", err, source.calls.Load())
				}
			} else if c.handle.LossError() != nil {
				t.Fatalf("abandoned %s became loss: %v", result, c.handle.LossError())
			}
		})
	}
}

func TestRenewalLocalStopCancelsPendingRequest(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := &initialRenewalClock{}
	clock.nanos.Store(time.Now().UnixNano())
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	h := newLeaseHandle(parent, lossTestBinding(), nil, nil)
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		if calls.Add(1) == 2 {
			close(entered)
			<-release
			defer close(returned)
		}
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Minute)}, nil
	}), 100*time.Millisecond)
	c.now = clock.now
	c.schedule = func(time.Duration, func()) renewalTimer { return renewalManualTimer{} }
	controlled := installRenewalDeadlineClock(c, clock)
	defer func() {
		h.Retire()
		close(release)
		waitRenewalSignal(t, returned, "stopped provider not joined")
		c.stop()
	}()
	if err := c.admit(5*time.Minute, false); err != nil {
		t.Fatal(err)
	}
	<-controlled.contexts
	done := make(chan error, 1)
	go func() { done <- c.renew(false, false) }()
	rpc := <-controlled.contexts
	waitRenewalSignal(t, entered, "pending local-stop request not entered")
	cancel()
	waitRenewalSignal(t, rpc.Done(), "local stop did not cancel request")
	var loss *executor.LeaseLostError
	if err := awaitRenewalResult(t, done); !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossCancelled {
		t.Fatalf("local stop relabeled as renewal failure: %v", err)
	}
	_ = c.renew(false, false)
	if calls.Load() != 2 {
		t.Fatal("local stop replaced provider")
	}
	source := &renewalControlSource{}
	if err := guardTaskSource(source, h).Complete(context.WithoutCancel(h.Context()), h.binding.Lease.Token, executor.RunResult{}); !errors.Is(err, executor.ErrLeaseLost) || source.calls.Load() != 0 {
		t.Fatal("local stop admitted terminal write")
	}
}
