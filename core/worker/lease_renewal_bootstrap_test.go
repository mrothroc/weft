package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type initialRenewalClock struct{ nanos atomic.Int64 }

func (c *initialRenewalClock) now() time.Time          { return time.Unix(0, c.nanos.Load()).UTC() }
func (c *initialRenewalClock) advance(d time.Duration) { c.nanos.Add(int64(d)) }

func initialRenewalController(t *testing.T, cadence time.Duration, provider LeaseRenewer) (*renewalController, *initialRenewalClock) {
	t.Helper()
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{ExecutionID: "execution", TaskID: "task", Lease: executor.LeaseRef{Token: "row", Generation: "1"}}, nil, nil)
	clock := &initialRenewalClock{}
	clock.nanos.Store(time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC).UnixNano())
	c := newRenewalController(h, provider, cadence)
	c.now = clock.now
	c.schedule = func(time.Duration, func()) renewalTimer { return renewalManualTimer{} }
	t.Cleanup(func() { c.stop(); h.Retire() })
	return c, clock
}

func checkInitialRenewalDelay(t *testing.T, cadence time.Duration, resume bool) {
	t.Helper()
	var clock *initialRenewalClock
	var calls atomic.Int32
	finished := make(chan struct{})
	validity := 5 * time.Minute
	if resume && cadence == time.Millisecond {
		validity = 20 * time.Millisecond
	}
	provider := renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		defer close(finished)
		calls.Add(1)
		start := clock.now()
		timer := time.NewTimer(5 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return LeaseRenewal{}, context.Cause(ctx)
		case <-timer.C:
			clock.advance(5 * time.Millisecond)
			return LeaseRenewal{Lease: ref, ServerTime: start, ExpiresAt: start.Add(validity)}, nil
		}
	})
	registration := RegisterResponse{Accepted: true, HeartbeatInterval: cadence}
	c, testClock := initialRenewalController(t, registration.HeartbeatInterval, provider)
	clock = testClock
	ttl := validity
	if resume {
		ttl = 0
	}
	err := c.admit(ttl, resume)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("initial renewal provider did not drain")
	}
	if err != nil {
		t.Fatalf("initial renewal rejected %s cadence with 5ms RPC: %v", cadence, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("initial renewal calls=%d, want one", calls.Load())
	}
	if c.cadence != cadence {
		t.Fatalf("registered cadence changed: got %s, want %s", c.cadence, cadence)
	}
	if c.handle.LossError() != nil {
		t.Fatal("initial renewal admitted with lost authority")
	}
}

func TestInitialRenewalDelayedAdmission(t *testing.T) {
	for _, resume := range []bool{false, true} {
		name := "fresh"
		if resume {
			name = "resume"
		}
		t.Run(name, func(t *testing.T) { checkInitialRenewalDelay(t, time.Millisecond, resume) })
	}
}
func TestInitialRenewalNormalCadence(t *testing.T) {
	for _, resume := range []bool{false, true} {
		name := "fresh"
		if resume {
			name = "resume"
		}
		t.Run(name, func(t *testing.T) { checkInitialRenewalDelay(t, 30*time.Second, resume) })
	}
}

func TestInitialRenewalInvalidCadence(t *testing.T) {
	for _, cadence := range []time.Duration{0, -time.Millisecond} {
		t.Run(cadence.String(), func(t *testing.T) {
			var calls atomic.Int32
			c, _ := initialRenewalController(t, cadence, renewalFunc(func(context.Context, executor.LeaseRef) (LeaseRenewal, error) {
				calls.Add(1)
				return LeaseRenewal{}, nil
			}))
			if err := c.admit(time.Second, false); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("invalid cadence admitted: %v", err)
			}
			if calls.Load() != 0 {
				t.Fatal("invalid cadence reached renewal provider")
			}
		})
	}
}

func TestInitialRenewalResumeCeilingUsesRawCadence(t *testing.T) {
	for _, validity := range []time.Duration{20 * time.Millisecond, 21 * time.Millisecond} {
		t.Run(validity.String(), func(t *testing.T) {
			var clock *initialRenewalClock
			c, testClock := initialRenewalController(t, time.Millisecond, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				now := clock.now()
				return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(validity)}, nil
			}))
			clock = testClock
			err := c.admit(0, true)
			if validity == 20*time.Millisecond {
				if err != nil {
					t.Fatalf("at-ceiling resume authority refused: %v", err)
				}
			} else {
				var loss *executor.LeaseLostError
				if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable {
					t.Fatalf("excessive resume validity admitted: %v", err)
				}
			}
			if c.ceiling != 20*time.Millisecond {
				t.Fatalf("resume ceiling changed: got %s, want 20ms", c.ceiling)
			}
		})
	}
}

func TestInitialRenewalCannotExtendAuthority(t *testing.T) {
	for _, resume := range []bool{false, true} {
		name := "fresh"
		if resume {
			name = "resume"
		}
		t.Run(name, func(t *testing.T) {
			var clock *initialRenewalClock
			c, testClock := initialRenewalController(t, time.Millisecond, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				start := clock.now()
				clock.advance(15 * time.Millisecond)
				return LeaseRenewal{Lease: ref, ServerTime: start, ExpiresAt: start.Add(10 * time.Millisecond)}, nil
			}))
			clock = testClock
			ttl := 500 * time.Millisecond
			if resume {
				ttl = 0
			}
			var loss *executor.LeaseLostError
			if err := c.admit(ttl, resume); !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable {
				t.Fatalf("exhausted initial renewal authority admitted: %v", err)
			}
		})
	}
}

func TestRollingRenewalUsesConfirmedDeadline(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		cadence, remaining, elapsed time.Duration
	}{
		{"raw_cadence", time.Millisecond, time.Second, 2 * time.Millisecond},
		{"remaining_authority", 30 * time.Second, 2 * time.Second, 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var clock *initialRenewalClock
			var calls atomic.Int32
			c, testClock := initialRenewalController(t, tc.cadence, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				start := clock.now()
				if calls.Add(1) > 1 {
					clock.advance(tc.elapsed)
				}
				return LeaseRenewal{Lease: ref, ServerTime: start, ExpiresAt: start.Add(time.Minute)}, nil
			}))
			clock = testClock
			if err := c.admit(time.Minute, false); err != nil {
				t.Fatalf("initial authority refused: %v", err)
			}
			c.mu.Lock()
			c.deadline = clock.now().Add(tc.remaining)
			c.handle.mu.Lock()
			c.handle.authorityDeadline = c.deadline
			c.handle.mu.Unlock()
			c.mu.Unlock()
			err := c.renew(false, false)
			if tc.elapsed < tc.remaining {
				if err != nil || calls.Load() != 2 {
					t.Fatalf("cadence elapsed with confirmed authority remaining: err=%v calls=%d", err, calls.Load())
				}
				return
			}
			var loss *executor.LeaseLostError
			if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossExpired {
				t.Fatalf("renewal crossed confirmed expiry without expired loss: %v", err)
			}
		})
	}
}

func TestInitialRenewalBudget(t *testing.T) {
	for _, tc := range []struct {
		name               string
		cadence, ttl, want time.Duration
		resume             bool
	}{
		{"tiny_fresh", time.Millisecond, 5 * time.Minute, 5*time.Minute - 100*time.Millisecond, false},
		{"tiny_resume", time.Millisecond, 0, time.Second, true},
		{"short_ttl", time.Millisecond, 50 * time.Millisecond, 49500 * time.Microsecond, false},
		{"normal_fresh", 30 * time.Second, 5 * time.Minute, 5*time.Minute - 100*time.Millisecond, false},
		{"normal_resume", 30 * time.Second, 0, 30 * time.Second, true},
		{"normal_short_ttl", 30 * time.Second, 50 * time.Millisecond, 49500 * time.Microsecond, false},
		{"ttl_below_cadence", 30 * time.Second, 10 * time.Second, 9900 * time.Millisecond, false},
		{"short_lease_rapid_heartbeat", 250 * time.Millisecond, 4 * time.Second, 3960 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := initialRenewalTimeout(tc.cadence, tc.ttl, tc.resume)
			t.Logf("cadence=%s ttl=%s resume=%t computed budget=%s", tc.cadence, tc.ttl, tc.resume, got)
			if got != tc.want {
				t.Fatalf("initial RPC budget: got %s, want %s", got, tc.want)
			}
		})
	}
}

// The workspace activity write after an accepted renewal is bounded by the
// cadence allowance and the terminal drain budget, never by a rapid cadence alone.
func TestActivityWriteBudget(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cadence, want time.Duration
	}{
		{"rapid_heartbeat", 100 * time.Millisecond, minimumInitialRenewalTimeout},
		{"at_the_floor", time.Second, time.Second},
		{"between_floor_and_drain", 2 * time.Second, 2 * time.Second},
		{"at_the_drain_budget", executor.TerminalDrainBudget, executor.TerminalDrainBudget},
		{"slow_heartbeat", 30 * time.Second, executor.TerminalDrainBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := activityWriteBudget(tc.cadence); got != tc.want {
				t.Fatalf("activity write budget for cadence %s: got %s, want %s", tc.cadence, got, tc.want)
			}
		})
	}
}

// A fresh grant's first renewal may wait behind peers for longer than a second:
// it succeeds while the advertised validity lasts, and the wait is charged to
// the confirmed deadline. The fake clock is the only time source; the request
// context expires exactly when that clock passes the budget the controller chose.
func TestInitialRenewalWaitsWithinGrantValidity(t *testing.T) {
	const ttl, queued = 4 * time.Second, 1500 * time.Millisecond
	near := func(got, want time.Duration) bool { return got <= want && got > want-100*time.Millisecond }
	for _, tc := range []struct {
		name    string
		resume  bool
		admit   time.Duration
		granted bool
	}{
		{"fresh", false, ttl, true},
		// Resume has no advertised TTL and keeps the one-second floor.
		{"resume", true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var clock *initialRenewalClock
			var budget time.Duration
			var expire context.CancelCauseFunc
			c, testClock := initialRenewalController(t, 250*time.Millisecond, renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
				start := clock.now()
				clock.advance(queued) // The store writer was busy with peers for this long.
				if budget <= queued {
					expire(context.DeadlineExceeded)
					return LeaseRenewal{}, context.Cause(ctx)
				}
				return LeaseRenewal{Lease: ref, ServerTime: start, ExpiresAt: start.Add(ttl)}, nil
			}))
			clock = testClock
			c.requestContext = func(parent context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
				// The controller converts its budget to a wall deadline; recover the
				// budget, which the elapsed instructions shorten by a little.
				budget = time.Until(deadline)
				ctx, cancel := context.WithCancelCause(parent)
				expire = cancel
				return ctx, func() { cancel(context.Canceled) }
			}
			start := clock.now()
			err := c.admit(tc.admit, tc.resume)
			if !tc.granted {
				var loss *executor.LeaseLostError
				if !near(budget, time.Second) || !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable {
					t.Fatalf("resume first renewal: budget=%s err=%v, want the one-second floor to expire", budget, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("first renewal queued %s inside a %s grant was refused (budget %s): %v", queued, ttl, budget, err)
			}
			if want := ttl - renewalMargin(ttl); !near(budget, want) {
				t.Fatalf("first renewal budget: got %s, want %s", budget, want)
			}
			c.mu.Lock()
			deadline := c.deadline
			c.mu.Unlock()
			if want := start.Add(ttl - renewalMargin(ttl)); !deadline.Equal(want) {
				t.Fatalf("confirmed deadline: got %s, want %s anchored at request start", deadline, want)
			}
		})
	}
}
