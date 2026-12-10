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

type campaignRenewer struct {
	clock      *initialRenewalClock
	calls      atomic.Int32
	active     atomic.Int32
	maximum    atomic.Int32
	persistent bool
	next       chan struct{}
	release    chan struct{}
}

func (*campaignRenewer) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (r *campaignRenewer) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	active := r.active.Add(1)
	defer r.active.Add(-1)
	for prior := r.maximum.Load(); active > prior; prior = r.maximum.Load() {
		if r.maximum.CompareAndSwap(prior, active) {
			break
		}
	}
	n := r.calls.Add(1)
	if n > 1 && (r.persistent || n <= 5) {
		binding, _ := executor.LeaseBindingFromContext(ctx)
		return LeaseRenewal{}, &executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "renewal_update"}
	}
	if n == 6 && r.next != nil {
		close(r.next)
		<-r.release
	}
	now := r.clock.now()
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Second)}, nil
}

func newCampaignController(t *testing.T, r *campaignRenewer) (*renewalController, *settlementWatchdog, func()) {
	t.Helper()
	c, clock := initialRenewalController(t, 4*time.Millisecond, r)
	r.clock = clock
	watchdog := &settlementWatchdog{}
	var expire func()
	c.schedule = func(_ time.Duration, callback func()) renewalTimer { expire = callback; return watchdog }
	if err := c.admit(5*time.Second, false); err != nil {
		t.Fatal(err)
	}
	c.handle.renewal = c
	return c, watchdog, expire
}

func TestRenewalExhaustedCampaignPreservesAuthorityAndRetriggers(t *testing.T) {
	r := &campaignRenewer{}
	c, watchdog, _ := newCampaignController(t, r)
	epoch, deadline := c.epoch, c.deadline
	if err := signalRunLeaseRenewal(c.handle, nil); err != nil || c.handle.LossError() != nil {
		t.Fatalf("completed bound transients exhausted campaign with TTL remaining and revoked lease: err=%v loss=%v", err, c.handle.LossError())
	}
	if r.calls.Load() != 5 || c.epoch != epoch || !c.deadline.Equal(deadline) || watchdog.stopped.Load() || !c.handle.Active() {
		t.Fatalf("exhaustion changed authority or call bound: calls=%d epoch=%d deadline=%v", r.calls.Load(), c.epoch, c.deadline)
	}
	c.handle.mu.Lock()
	pending := c.handle.attemptDone
	c.handle.mu.Unlock()
	if pending != nil {
		t.Fatal("completed campaign retained terminal join")
	}
	r.clock.advance(c.cadence)
	if err := signalRunLeaseRenewal(c.handle, nil); err != nil {
		t.Fatal(err)
	}
	if r.calls.Load() != 6 || c.epoch != epoch+1 || !c.deadline.After(deadline) || r.maximum.Load() != 1 {
		t.Fatal("following trigger did not accept a serialized renewal")
	}
}

func TestRenewalPersistentTransientCampaignsExpireWithoutWrites(t *testing.T) {
	r := &campaignRenewer{persistent: true}
	c, watchdog, expire := newCampaignController(t, r)
	source := &renewalControlSource{}
	if err := guardTaskSource(source, c.handle).Progress(c.handle.Context(), c.handle.Binding().Lease.Token, 10, "ready"); err != nil {
		t.Fatal(err)
	}
	epoch, deadline := c.epoch, c.deadline
	for campaign := range 2 {
		if err := signalRunLeaseRenewal(c.handle, nil); err != nil {
			t.Fatalf("transient campaign %d revoked before confirmed expiry: %v", campaign, err)
		}
		if c.epoch != epoch || !c.deadline.Equal(deadline) || watchdog.stopped.Load() || r.calls.Load() != int32(1+4*(campaign+1)) {
			t.Fatal("transient campaign changed authority or work bound")
		}
		r.clock.advance(c.cadence)
	}
	r.clock.advance(deadline.Sub(r.clock.now()))
	expire()
	var lost *executor.LeaseLostError
	if !errors.As(c.handle.LossError(), &lost) || lost.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("persistent transients did not expire through watchdog: %v", c.handle.LossError())
	}
	assertRenewalLossBlocksWrites(t, c, source)
	if err := signalRunLeaseRenewal(c.handle, nil); !errors.Is(err, executor.ErrLeaseLost) || r.calls.Load() != 9 {
		t.Fatal("expiry admitted another campaign")
	}
}

func TestRunRenewalCadenceRetriggersExhaustedCampaign(t *testing.T) {
	r := &campaignRenewer{next: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(r.release) }) }
	defer unblock()
	c, watchdog, _ := newCampaignController(t, r)
	epoch, deadline := c.epoch, c.deadline
	accepted := make(chan struct{}, 1)
	c.schedule = func(time.Duration, func()) renewalTimer {
		select {
		case accepted <- struct{}{}:
		default:
		}
		return renewalManualTimer{}
	}
	stop := runRenewalCadence(c.handle.Context(), c.handle, c.cadence, nil)
	defer stop()
	waitRenewalSignal(t, r.next, "standalone ticker stopped after transient campaign exhaustion")
	c.mu.Lock()
	unchanged := c.epoch == epoch && c.deadline.Equal(deadline)
	c.mu.Unlock()
	if !unchanged || c.handle.LossError() != nil || watchdog.stopped.Load() || r.calls.Load() != 6 || r.maximum.Load() != 1 {
		t.Fatal("ticker inferred authority or overlapped campaigns")
	}
	unblock()
	waitRenewalSignal(t, accepted, "following ticker campaign did not renew")
	stop()
}

func TestWorkerLoopRetriggersExhaustedRenewalCampaign(t *testing.T) {
	clock := &initialRenewalClock{}
	clock.nanos.Store(time.Now().UnixNano())
	r := &campaignRenewer{clock: clock}
	w := NewWorkerLoop(r, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	w.runs.cadence = 4 * time.Millisecond
	lease := &executor.TaskLease{Run: fixtureRun("pool-exhaustion", "1"), ExecutionID: "pool-exhaustion", TaskID: "pool-exhaustion", LeaseToken: "pool-exhaustion", LeaseGeneration: "1", LeaseTimeout: 5 * time.Second}
	_, h, err := w.captureExecution(t.Context(), lease, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.retireExecution(h)
	if err := w.startLeaseRenewal(h, lease.LeaseTimeout, false); err != nil {
		t.Fatal(err)
	}
	c := h.renewal
	c.now = clock.now
	h.mu.Lock()
	h.authorityNow = clock.now
	h.mu.Unlock()
	watchdog := &settlementWatchdog{}
	c.mu.Lock()
	c.timer.Stop()
	c.timer = watchdog
	c.mu.Unlock()
	accepted := make(chan struct{}, 1)
	c.schedule = func(time.Duration, func()) renewalTimer {
		select {
		case accepted <- struct{}{}:
		default:
		}
		return renewalManualTimer{}
	}
	epoch, deadline := c.epoch, c.deadline
	w.renewLiveLeases()
	waitPoolRenewalIdle(t, c)
	if h.LossError() != nil {
		t.Fatalf("pool exhausted bound transients revoked confirmed grant: %v", h.LossError())
	}
	if r.calls.Load() != 5 || c.epoch != epoch || !c.deadline.Equal(deadline) || watchdog.stopped.Load() {
		t.Fatal("pool exhaustion extended or stopped authority")
	}
	clock.advance(c.cadence)
	w.renewLiveLeases()
	waitRenewalSignal(t, accepted, "following pool scan did not renew")
	waitPoolRenewalIdle(t, c)
	if r.calls.Load() != 6 || c.epoch != epoch+1 || r.maximum.Load() != 1 || h.LossError() != nil {
		t.Fatal("pool did not renew serially after exhaustion")
	}
}
