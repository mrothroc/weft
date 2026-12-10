package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// Exercises the standalone driver's stop and the independent production
// watchdog with a controlled authority clock/scheduler. Real active renewal
// across multiple TTLs is covered by the host integration test. A provider's
// entry signal is not proof that its acknowledgement has been accepted.
func TestRunOnceCadenceStoppedKeepsWatchdog(t *testing.T) {
	binding := executor.LeaseBinding{ExecutionID: "fixture", Lease: executor.LeaseRef{Token: "fixture", Generation: "1"}}
	h := newLeaseHandle(t.Context(), binding, nil, nil)
	defer h.Retire()
	var calls atomic.Int32
	clock := &initialRenewalClock{}
	clock.nanos.Store(time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC).UnixNano())
	authority := renewalFunc(func(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		calls.Add(1)
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(200 * time.Millisecond)}, nil
	})
	controller := newRenewalController(h, authority, 20*time.Millisecond)
	controller.now = clock.now
	var expire func()
	controller.schedule = func(delay time.Duration, callback func()) renewalTimer {
		if delay != 198*time.Millisecond {
			t.Fatalf("unexpected expiry margin: %s", delay)
		}
		expire = callback
		return renewalManualTimer{}
	}
	if err := controller.admit(200*time.Millisecond, false); err != nil {
		t.Fatal(err)
	}
	// Install the admitted controller exactly as bootstrapRunLeaseRenewal does.
	h.mu.Lock()
	h.renewal = controller
	h.mu.Unlock()
	if calls.Load() != 1 || expire == nil || !h.Active() {
		t.Fatal("finite authority was not admitted")
	}

	// Stop before a ticker RPC can begin: this check concerns independence of
	// cadence shutdown and expiry, not real-time RPC scheduling. An already
	// cancelled driver context supplies a deterministic stop barrier. The ticker
	// is parked beyond this test's execution; neither the 20ms RPC budget nor
	// the 200ms lease/watchdog validity is widened or awaited.
	driver, cancel := context.WithCancel(t.Context())
	cancel()
	stop := runRenewalCadence(driver, h, time.Hour, nil)
	stop()
	controller.mu.Lock()
	stopped, deadline := controller.stopped, controller.deadline
	controller.mu.Unlock()
	if stopped || !h.Active() || h.Context().Err() != nil {
		t.Fatal("cadence stop revoked authority or stopped watchdog")
	}
	if calls.Load() != 1 {
		t.Fatal("stopped cadence renewed again")
	}

	clock.advance(deadline.Sub(clock.now()))
	expire() // Invoke the actual callback installed by renewalController.renew.
	select {
	case <-h.Context().Done():
	default:
		t.Fatal("stopping heartbeat also stopped expiry watchdog")
	}
	var lost *executor.LeaseLostError
	if !errors.As(h.LossError(), &lost) || lost.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("not expiry: %v", h.LossError())
	}
	if calls.Load() != 1 {
		t.Fatal("expiry depended on another renewal")
	}
}
