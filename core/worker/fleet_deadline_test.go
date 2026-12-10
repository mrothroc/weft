package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type fleetClockRenewer struct {
	elapsed atomic.Int64
	call    func(context.Context, executor.LeaseRef) (LeaseRenewal, error)
}

func (r *fleetClockRenewer) FleetElapsedNow() time.Time {
	return time.Unix(0, r.elapsed.Load())
}

func (r *fleetClockRenewer) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	return r.call(ctx, ref)
}

func TestFleetRenewalDeadlineUsesRequestStartDespiteWallSkew(t *testing.T) {
	for _, tc := range []struct {
		name string
		skew time.Duration
	}{{"wall_ahead", 8 * time.Minute}, {"wall_behind", -8 * time.Minute}} {
		t.Run(tc.name, func(t *testing.T) {
			const remaining = 2 * time.Second
			const delay = 1200 * time.Millisecond
			ref := lossTestBinding().Lease
			r := &fleetClockRenewer{}
			r.elapsed.Store(int64(time.Second))
			start := r.FleetElapsedNow()
			r.call = func(_ context.Context, got executor.LeaseRef) (LeaseRenewal, error) {
				if got != ref {
					return LeaseRenewal{}, errors.New("wrong acquisition reached renewer")
				}
				r.elapsed.Add(int64(delay))
				return LeaseRenewal{Lease: ref, FleetRemaining: remaining}, nil
			}
			h := newLeaseHandle(t.Context(), lossTestBinding(), nil, nil)
			t.Cleanup(h.Retire)
			c := newRenewalControllerWithWallClock(h, r, time.Second, func() time.Time { return time.Now().Add(tc.skew) })
			t.Cleanup(c.stop)
			if err := c.admit(remaining, false); err != nil {
				t.Fatalf("live duration-only acknowledgment rejected after relay delay: %v", err)
			}

			want := start.Add(remaining - renewalMargin(remaining))
			if !c.deadline.Equal(want) {
				t.Fatalf("confirmed deadline = %v, want request-start deadline %v", c.deadline, want)
			}
			r.elapsed.Store(want.Add(-time.Millisecond).UnixNano())
			if err := h.Check(); err != nil {
				t.Fatalf("live lease expired early with wall skew %s: %v", tc.skew, err)
			}
			// Simulate a wake after elapsed time advances while a watchdog
			// is still unscheduled. Check must close admission itself.
			r.elapsed.Store(want.UnixNano())
			if err := h.Check(); err == nil {
				t.Fatal("effect admitted at the request-start deadline")
			}
			select {
			case <-h.Context().Done():
			default:
				t.Fatal("expiry check did not cancel active execution")
			}
		})
	}
}

func TestFleetRenewalCannotCrossPriorConfirmedDeadline(t *testing.T) {
	const ttl = 2 * time.Second
	binding := lossTestBinding()
	r := &fleetClockRenewer{}
	r.elapsed.Store(int64(time.Second))
	r.call = func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		return LeaseRenewal{Lease: ref, FleetRemaining: ttl}, nil
	}
	h := newLeaseHandle(t.Context(), binding, nil, nil)
	t.Cleanup(h.Retire)
	c := newRenewalController(h, r, time.Second)
	t.Cleanup(c.stop)
	if err := c.admit(ttl, false); err != nil {
		t.Fatalf("bootstrap fleet renewal: %v", err)
	}
	prior := c.deadline

	// A healthy rolling renewal must be able to extend the lease.
	r.elapsed.Add(int64(500 * time.Millisecond))
	if err := c.renew(false, false); err != nil || !c.deadline.After(prior) {
		t.Fatalf("on-time rolling renewal did not advance the confirmed deadline: %v", err)
	}

	prior = c.deadline
	r.elapsed.Store(prior.Add(-250 * time.Millisecond).UnixNano())
	r.call = func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		r.elapsed.Store(prior.Add(time.Millisecond).UnixNano())
		return LeaseRenewal{Lease: ref, FleetRemaining: ttl}, nil
	}
	var loss *executor.LeaseLostError
	if err := c.renew(false, false); !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("late fleet renewal should lose the acquisition at its prior bound: %v", err)
	}
	if !c.deadline.Equal(prior) {
		t.Fatal("late renewal replaced the last confirmed deadline")
	}
}

func TestFleetDeadlineRejectsReplyAtOrAfterPriorBound(t *testing.T) {
	start := time.Unix(0, int64(time.Second))
	prior := start.Add(500 * time.Millisecond)
	const remaining = 2 * time.Second
	// The new grant's own duration covers every receipt time below. Only the
	// previous confirmed bound separates the accepted and refused cases.
	before := prior.Add(-time.Nanosecond)
	want := start.Add(remaining - renewalMargin(remaining))
	if got, err := fleetRenewalDeadline(start, before, prior, remaining); err != nil || !got.Equal(want) {
		t.Fatalf("valid pre-cutoff renewal deadline = %v, want %v: %v", got, want, err)
	}
	for _, receipt := range []time.Time{prior, prior.Add(time.Nanosecond)} {
		if _, err := fleetRenewalDeadline(start, receipt, prior, remaining); err == nil {
			t.Errorf("renewal accepted at or past prior bound by %s", receipt.Sub(prior))
		}
	}
}

func TestFleetBlackholeExpiresAtWatchdogWithRenewalPending(t *testing.T) {
	const ttl = 2 * time.Second
	r := &fleetClockRenewer{}
	r.elapsed.Store(int64(time.Second))
	r.call = func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		return LeaseRenewal{Lease: ref, FleetRemaining: ttl}, nil
	}
	h := newLeaseHandle(t.Context(), lossTestBinding(), nil, nil)
	t.Cleanup(h.Retire)
	c := newRenewalController(h, r, time.Second)
	t.Cleanup(c.stop)

	// Advance elapsed time and fire the watchdog independently of the RPC,
	// which withholds both an acknowledgment and EOF.
	armed := make(chan func(), 1)
	c.schedule = func(_ time.Duration, expire func()) renewalTimer {
		armed <- expire
		return nil
	}
	if err := c.admit(ttl, false); err != nil {
		t.Fatalf("bootstrap fleet renewal before blackhole: %v", err)
	}
	deadline := c.deadline
	watchdog := <-armed
	blocked := make(chan struct{})
	r.call = func(ctx context.Context, _ executor.LeaseRef) (LeaseRenewal, error) {
		close(blocked)
		<-ctx.Done()
		return LeaseRenewal{}, ctx.Err()
	}
	renewalDone := make(chan error, 1)
	r.elapsed.Add(int64(500 * time.Millisecond))
	go func() { renewalDone <- c.renew(false, false) }()
	wait, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	select {
	case <-blocked:
	case err := <-renewalDone:
		t.Fatalf("rolling renewal failed before entering the blackhole: %v", err)
	case <-wait.Done():
		t.Fatal("rolling renewal did not enter the blackhole")
	}
	r.elapsed.Store(deadline.UnixNano())
	watchdog()
	if cause := context.Cause(h.Context()); !errors.Is(cause, executor.ErrLeaseLost) {
		t.Fatalf("watchdog did not cancel active execution at its last confirmed deadline: %v", cause)
	}
	select {
	case err := <-renewalDone:
		if !errors.Is(err, executor.ErrLeaseLost) {
			t.Fatalf("blackholed renewal did not return lease loss: %v", err)
		}
	case <-wait.Done():
		t.Fatal("blackholed renewal stayed pending after watchdog expiry")
	}
}
