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

type settlementWatchdog struct{ stopped atomic.Bool }

func (w *settlementWatchdog) Stop() bool { return w.stopped.CompareAndSwap(false, true) }

type settlementControlSource struct {
	renewalControlSource
	handle  *LeaseHandle
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newSettlementControlSource(h *LeaseHandle) *settlementControlSource {
	return &settlementControlSource{handle: h, entered: make(chan struct{}), release: make(chan struct{})}
}
func (s *settlementControlSource) unblock() { s.once.Do(func() { close(s.release) }) }
func (s *settlementControlSource) Complete(ctx context.Context, _ string, _ executor.RunResult) error {
	close(s.entered)
	<-s.release
	s.handle.mu.Lock()
	defer s.handle.mu.Unlock()
	if loss := s.handle.outcome.LossError(); loss != nil {
		return loss
	}
	if s.handle.ctx.Err() != nil {
		return context.Cause(s.handle.ctx)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	s.calls.Add(1)
	return nil
}

func checkRenewalLossDuringSettlement(t *testing.T, prepared, expired bool, reason executor.LeaseLossReason) {
	t.Helper()
	var c *renewalController
	var clock *initialRenewalClock
	var calls atomic.Int32
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	provider := renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		if calls.Add(1) == 2 {
			close(entered)
			<-release
			defer close(returned)
			if !expired {
				b := c.handle.Binding()
				return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{Lease: b.Lease, ExecutionID: b.ExecutionID, TaskID: b.TaskID, Reason: reason}, Err: errors.New("provider renewal refused")}
			}
		}
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Minute)}, nil
	})
	c, clock = initialRenewalController(t, 100*time.Millisecond, provider)
	controlled := installRenewalDeadlineClock(c, clock)
	watchdog := &settlementWatchdog{}
	var expire func()
	c.schedule = func(_ time.Duration, callback func()) renewalTimer { expire = callback; return watchdog }
	if err := c.admit(5*time.Minute, false); err != nil {
		t.Fatal(err)
	}
	<-controlled.contexts
	c.handle.renewal = c
	source := newSettlementControlSource(c.handle)
	defer func() {
		source.unblock()
		c.handle.Retire()
		unblock()
		waitRenewalSignal(t, returned, "provider not joined")
	}()
	renewed := make(chan error, 1)
	go func() { renewed <- c.renew(false, false) }()
	rpc := <-controlled.contexts
	waitRenewalSignal(t, entered, "pending renewal not entered")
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
		terminal <- guardTaskSource(source, c.handle).Complete(ctx, c.handle.Binding().Lease.Token, executor.RunResult{})
	}()
	waitRenewalSignal(t, source.entered, "terminal join waited for renewal provider")
	waitRenewalSignal(t, rpc.Done(), "settlement did not cancel request")
	if err := awaitRenewalResult(t, renewed); err != nil {
		t.Fatalf("settlement abandonment became loss: %v", err)
	}
	if c.handle.LossError() != nil || watchdog.stopped.Load() || calls.Load() != 2 {
		t.Fatal("settlement revoked, retried or stopped the watchdog")
	}
	if expired {
		reason = executor.LeaseLossExpired
		clock.advance(c.deadline.Sub(clock.now()))
		expire()
	} else {
		unblock()
	}
	waitRenewalSignal(t, c.handle.Context().Done(), "definite loss waited for terminal report")
	var loss *executor.LeaseLostError
	if !errors.As(c.handle.LossError(), &loss) || loss.Loss.Reason != reason {
		t.Fatalf("definite loss did not win settlement: %v", c.handle.LossError())
	}
	source.unblock()
	if err := awaitRenewalResult(t, terminal); !errors.Is(err, executor.ErrLeaseLost) || source.calls.Load() != 0 {
		t.Fatalf("terminal mutation after loss: err=%v commits=%d", err, source.calls.Load())
	}
	_ = c.renew(false, false)
	if calls.Load() != 2 {
		t.Fatal("lost settlement admitted replacement renewal")
	}
}
func TestRenewalDefiniteLossDuringSettlementWins(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		name := "beginTerminal"
		if prepared {
			name = "Prepare"
		}
		t.Run(name, func(t *testing.T) {
			checkRenewalLossDuringSettlement(t, prepared, false, executor.LeaseLossOwnerMismatch)
		})
	}
}
func TestRenewalSettlementWatchdogRemainsArmed(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		name := "beginTerminal"
		if prepared {
			name = "Prepare"
		}
		t.Run(name, func(t *testing.T) { checkRenewalLossDuringSettlement(t, prepared, true, executor.LeaseLossExpired) })
	}
}

func TestRenewalUnavailableDuringSettlementWins(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		name := "beginTerminal"
		if prepared {
			name = "Prepare"
		}
		t.Run(name, func(t *testing.T) {
			checkRenewalLossDuringSettlement(t, prepared, false, executor.LeaseLossRenewalUnavailable)
		})
	}
}
