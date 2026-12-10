package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type renewalFunc func(context.Context, executor.LeaseRef) (LeaseRenewal, error)

func TestRenewalDoesNotRepublishLocalLoss(t *testing.T) {
	for _, wrap := range []bool{false, true} {
		t.Run(fmt.Sprintf("wrapped_%t", wrap), func(t *testing.T) {
			ref := executor.LeaseRef{Token: "row", Generation: "1"}
			h := newLeaseHandle(t.Context(), executor.LeaseBinding{ExecutionID: "execution", TaskID: "task", Lease: ref}, nil, nil)
			defer h.Retire()
			h.mu.Lock()
			h.authorityDeadline = time.Now().Add(time.Minute)
			h.mu.Unlock()

			started, release := make(chan struct{}), make(chan struct{})
			c := newRenewalController(h, renewalFunc(func(ctx context.Context, _ executor.LeaseRef) (LeaseRenewal, error) {
				close(started)
				<-ctx.Done()
				<-release
				err := context.Cause(ctx)
				if wrap {
					err = fmt.Errorf("renewal interrupted: %w", err)
				}
				return LeaseRenewal{}, err
			}), time.Second)
			ctx, cancel := context.WithCancelCause(h.Context())
			defer cancel(context.Canceled)
			replies := make(chan renewalReply, 1)
			published := make(chan struct{})
			go func() {
				defer close(published)
				c.publishRenewal(&renewalRequest{ctx: ctx, cancel: cancel}, replies)
			}()
			waitRenewalSignal(t, started, "renewal did not start")
			won := h.Lose(executor.LeaseLossExpired, nil)
			after := h.outcome.Snapshot()
			h.Retire()
			close(release)
			waitRenewalSignal(t, published, "renewal did not publish its reply")
			final := h.outcome.Snapshot()
			if !won || !errors.Is(after.Loss, executor.ErrLeaseLost) || after.Diagnostics != 0 || final != after {
				t.Fatalf("renewal changed joined outcome: diagnostics %d->%d, before=%+v after=%+v",
					after.Diagnostics, final.Diagnostics, after, final)
			}
		})
	}
}

func TestHeartbeatMatchingProviderRefusalRevokesBeforeDeadline(t *testing.T) {
	for _, reason := range []executor.LeaseLossReason{executor.LeaseLossExpired, executor.LeaseLossOwnerMismatch} {
		t.Run(string(reason), func(t *testing.T) {
			var clock *initialRenewalClock
			refuse := false
			provider := renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				if refuse {
					b, _ := executor.LeaseBindingFromContext(ctx)
					return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{
						ExecutionID: b.ExecutionID, TaskID: b.TaskID, Lease: ref, Reason: reason,
					}}
				}
				now := clock.now()
				return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
			})
			c, at := initialRenewalController(t, time.Second, provider)
			clock = at
			if err := c.admit(time.Minute, false); err != nil {
				t.Fatal(err)
			}
			c.handle.renewal = c
			if !clock.now().Before(c.deadline) || !c.handle.Active() {
				t.Fatal("bootstrap left no local authority")
			}
			refuse = true
			err := signalRunLeaseRenewal(c.handle, nil)
			var loss *executor.LeaseLostError
			if !errors.As(err, &loss) || loss.Loss.Reason != reason || c.handle.Active() || !clock.now().Before(c.deadline) {
				t.Fatalf("heartbeat did not revoke on provider %s before the local deadline: %v", reason, err)
			}
		})
	}
}

func (f renewalFunc) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	return f(ctx, ref)
}

func TestResumeRenewalBoundedAuthority(t *testing.T) {
	for _, tc := range []struct {
		name     string
		validity time.Duration
		accepted bool
	}{
		{"ceiling", 20 * time.Second, true}, {"above", 20*time.Second + time.Nanosecond, false}, {"zero", 0, false}, {"negative", -time.Nanosecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLeaseHandle(context.Background(), executor.LeaseBinding{ExecutionID: "execution", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}, nil, nil)
			defer h.Retire()
			calls := 0
			c := newRenewalController(h, renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				calls++
				now := time.Now().UTC()
				return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(tc.validity)}, nil
			}), time.Second)
			err := c.admit(0, true)
			if tc.accepted && err != nil {
				t.Fatalf("at-ceiling authority refused: %v", err)
			}
			if !tc.accepted && err == nil {
				t.Fatal("excessive or nonpositive resume validity admitted")
			}
			if calls != 1 {
				t.Fatalf("bootstrap calls=%d, want exactly one", calls)
			}
			if !tc.accepted && !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("invalid authority not classified as loss: %v", err)
			}
			c.stop()
		})
	}
}

func TestRenewalReplyCannotReviveAcceptedTerminal(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	entered, release := make(chan struct{}), make(chan struct{})
	c := newRenewalController(h, renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		close(entered)
		<-release
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Second)}, nil
	}), time.Second)
	defer c.stop()
	done := make(chan error, 1)
	go func() { done <- c.admit(time.Second, false) }()
	<-entered
	if err := h.beginTerminal(executor.TerminalReportComplete); err != nil {
		t.Fatal(err)
	}
	if err := h.ConfirmTerminal(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("discarded late reply produced an error: %v", err)
	}
	if h.LossError() != nil || !h.CanCleanup() || h.Active() || h.Check() == nil {
		t.Fatal("late renewal revoked confirmed completion")
	}
}

func TestFreshRenewalRequiresAdvertisedTTL(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	calls := 0
	c := newRenewalController(h, renewalFunc(func(context.Context, executor.LeaseRef) (LeaseRenewal, error) { calls++; return LeaseRenewal{}, nil }), time.Second)
	if err := c.admit(0, false); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("fresh missing TTL admitted: %v", err)
	}
	if calls != 0 {
		t.Fatal("fresh acquisition used resume bootstrap exception")
	}
}

func TestRenewalInvalidBootstrapHasNoAuthority(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cadence time.Duration
		change  func(*LeaseRenewal)
		calls   int
	}{
		{name: "zero-cadence", calls: 0},
		{name: "overflowing-ceiling", cadence: time.Duration(1<<63 - 1), calls: 0},
		{name: "missing-time", cadence: time.Second, calls: 1, change: func(a *LeaseRenewal) { a.ServerTime = time.Time{} }},
		{name: "wrong-ref", cadence: time.Second, calls: 1, change: func(a *LeaseRenewal) { a.Lease.Generation = "other" }},
		{name: "unrepresentable-validity", cadence: time.Second, calls: 1, change: func(a *LeaseRenewal) {
			a.ServerTime = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
			a.ExpiresAt = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLeaseHandle(t.Context(), executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "opaque-generation"}}, nil, nil)
			defer h.Retire()
			calls := 0
			c := newRenewalController(h, renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				calls++
				now := time.Now()
				a := LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Second)}
				if tc.change != nil {
					tc.change(&a)
				}
				return a, nil
			}), tc.cadence)
			defer c.stop()
			if err := c.admit(0, true); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("invalid bootstrap admitted: %v", err)
			}
			if calls != tc.calls {
				t.Fatalf("RPC calls=%d, want %d", calls, tc.calls)
			}
		})
	}
}

type renewalManualTimer struct{}

func (renewalManualTimer) Stop() bool { return true }

func TestRenewalWatchdogExpiresWithoutHeartbeat(t *testing.T) {
	observed := make(chan executor.LeaseLoss, 1)
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}, nil, func(l executor.LeaseLoss) { observed <- l })
	defer h.Retire()
	now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	c := newRenewalController(h, renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Second)}, nil
	}), time.Second)
	defer c.stop()
	c.now = func() time.Time { return now }
	var expire func()
	c.schedule = func(d time.Duration, f func()) renewalTimer {
		if d <= 0 || d >= time.Second {
			t.Fatalf("watchdog deadline lacks bounded margin: %s", d)
		}
		expire = f
		return renewalManualTimer{}
	}
	if err := c.admit(time.Second, false); err != nil {
		t.Fatal(err)
	}
	if expire == nil {
		t.Fatal("watchdog was not scheduled")
	}
	now = c.deadline
	expire()
	select {
	case loss := <-observed:
		if loss.Reason != executor.LeaseLossExpired || loss.Lease != h.binding.Lease {
			t.Fatalf("watchdog lost captured identity: %+v", loss)
		}
	default:
		t.Fatal("watchdog depended on heartbeat")
	}
	if !errors.Is(h.LossError(), executor.ErrLeaseLost) {
		t.Fatal("watchdog did not revoke handle")
	}
}

func TestRenewalTimingCannotRevokeAcceptedSoleFail(t *testing.T) {
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	if err := h.beginTerminal(executor.TerminalReportFail); err != nil {
		t.Fatal(err)
	}
	if err := h.ConfirmTerminal(); err != nil {
		t.Fatal(err)
	}
	if err := h.beginTerminal(executor.TerminalReportEscalate); err == nil {
		t.Fatal("report continuation admitted")
	}
	if h.loseRenewal(executor.LeaseLossExpired, errors.New("old watchdog")) || h.LossError() != nil {
		t.Fatal("old-grant timing revoked accepted Fail continuation")
	}
	if !h.CanCleanup() {
		t.Fatal("confirmed sole Fail withheld cleanup")
	}
	if h.Lose(executor.LeaseLossOwnerMismatch, errors.New("late report refusal")) {
		t.Fatal("late ownership refusal replaced confirmed sole Fail")
	}
}

func TestResumeBootstrapAttemptedOnce(t *testing.T) {
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	calls := 0
	c := newRenewalController(h, renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		calls++
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Second)}, nil
	}), time.Second)
	defer c.stop()
	if err := c.admit(0, true); err != nil {
		t.Fatal(err)
	}
	if err := c.admit(0, true); err == nil {
		t.Fatal("resume bootstrap was repeated")
	}
	if calls != 1 {
		t.Fatalf("bootstrap made %d RPCs, want one", calls)
	}
}

func TestRenewalUncertaintyCannotOverwriteAcceptedOutcome(t *testing.T) {
	for _, state := range []string{"complete", "fail", "retired"} {
		t.Run(state, func(t *testing.T) {
			h := newLeaseHandle(t.Context(), executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}, nil, nil)
			defer h.Retire()
			c := newRenewalController(h, nil, time.Second)
			defer c.stop()
			switch state {
			case "retired":
				h.Retire()
			default:
				kind := executor.TerminalReportComplete
				if state == "fail" {
					kind = executor.TerminalReportFail
				}
				if err := h.beginTerminal(kind); err != nil {
					t.Fatal(err)
				}
				if err := h.ConfirmTerminal(); err != nil {
					t.Fatal(err)
				}
				if state == "fail" {
					if err := h.beginTerminal(executor.TerminalReportEscalate); err == nil {
						t.Fatal("report continuation admitted")
					}
				}
			}
			if err := c.unavailable(errors.New("late RPC timeout")); err != nil {
				t.Fatalf("late renewal uncertainty overwrote accepted outcome: %v", err)
			}
			if h.LossError() != nil {
				t.Fatal("late renewal uncertainty fabricated loss")
			}
		})
	}
}
