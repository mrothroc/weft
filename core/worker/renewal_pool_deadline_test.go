package worker

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type poolDeadlineRenewer struct {
	mu       sync.Mutex
	calls    map[string]int
	bindings map[string]executor.LeaseBinding
	clock    *initialRenewalClock
	entered  chan struct{}
	release  chan struct{}
	active   atomic.Int32
	maximum  atomic.Int32
}

func (*poolDeadlineRenewer) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
func (r *poolDeadlineRenewer) RenewLease(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	r.mu.Lock()
	r.calls[ref.Token]++
	n := r.calls[ref.Token]
	binding := r.bindings[ref.Token]
	r.mu.Unlock()
	start := r.clock.now()
	if ref.Token == "pool-a" {
		inFlight := r.active.Add(1)
		defer r.active.Add(-1)
		for prior := r.maximum.Load(); inFlight > prior; prior = r.maximum.Load() {
			if r.maximum.CompareAndSwap(prior, inFlight) {
				break
			}
		}
		if n == 2 {
			close(r.entered)
			<-r.release
			return LeaseRenewal{}, &executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "renewal_update"}
		}
		if n == 3 {
			r.clock.advance(200 * time.Millisecond)
		}
	}
	return LeaseRenewal{Lease: ref, ServerTime: start, ExpiresAt: start.Add(5 * time.Second)}, nil
}
func (r *poolDeadlineRenewer) count(token string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[token]
}
func waitPoolRenewalIdle(t *testing.T, c *renewalController) {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for c.queued.Load() {
		select {
		case <-timer.C:
			t.Fatal("pool renewal trigger did not finish")
		default:
			runtime.Gosched()
		}
	}
}
func TestWorkerLoopRenewalPendingCoalescesAndKeepsHandlesIndependent(t *testing.T) {
	clock := &initialRenewalClock{}
	clock.nanos.Store(time.Now().UnixNano())
	r := &poolDeadlineRenewer{clock: clock, calls: make(map[string]int), bindings: make(map[string]executor.LeaseBinding), entered: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(r.release) }) }
	defer unblock()
	w := NewWorkerLoop(r, nil, nil, nil, nil, nil, WorkerIdentity{}, 2, time.Second, time.Second)
	w.runs.cadence = 100 * time.Millisecond
	handles := make(map[string]*LeaseHandle)
	accepted := make(map[string]chan struct{})
	for _, token := range []string{"pool-a", "pool-b"} {
		lease := &executor.TaskLease{Run: fixtureRun(token, "1"), ExecutionID: token, TaskID: token, LeaseToken: token, LeaseGeneration: "1", LeaseTimeout: 5 * time.Second}
		_, h, err := w.captureExecution(t.Context(), lease, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { w.retireExecution(h) })
		r.mu.Lock()
		r.bindings[token] = h.Binding()
		r.mu.Unlock()
		if err := w.startLeaseRenewal(h, lease.LeaseTimeout, false); err != nil {
			t.Fatal(err)
		}
		h.renewal.now = clock.now
		h.mu.Lock()
		h.authorityNow = clock.now
		h.mu.Unlock()
		cue := make(chan struct{}, 64)
		h.renewal.schedule = func(_ time.Duration, _ func()) renewalTimer { cue <- struct{}{}; return renewalManualTimer{} }
		handles[token], accepted[token] = h, cue
	}
	a, b := handles["pool-a"].renewal, handles["pool-b"].renewal
	controlled := installRenewalDeadlineClock(a, clock)
	before := a.epoch
	w.renewLiveLeases()
	rpc := <-controlled.contexts
	waitRenewalSignal(t, r.entered, "pool pending call not entered")
	waitRenewalSignal(t, accepted["pool-b"], "second handle blocked behind pending renewal")
	controlled.advance(300 * time.Millisecond)
	for i := 0; i < 16; i++ {
		w.renewLiveLeases()
	}
	if rpc.Err() != nil || !a.queued.Load() || r.count("pool-a") != 2 || handles["pool-a"].LossError() != nil {
		t.Fatalf("pool cadence replaced or revoked pending renewal: ctx=%v queued=%t calls=%d loss=%v", rpc.Err(), a.queued.Load(), r.count("pool-a"), handles["pool-a"].LossError())
	}
	unblock()
	waitRenewalSignal(t, accepted["pool-a"], "pool transient retry not accepted")
	waitPoolRenewalIdle(t, a)
	waitPoolRenewalIdle(t, b)
	a.mu.Lock()
	epoch := a.epoch
	a.mu.Unlock()
	if r.count("pool-a") != 3 || epoch != before+1 || r.maximum.Load() != 1 || handles["pool-a"].LossError() != nil || handles["pool-b"].LossError() != nil {
		t.Fatalf("pool retry/independence failed: calls=%d epoch=%d maximum=%d", r.count("pool-a"), epoch, r.maximum.Load())
	}
	w.renewLiveLeases()
	waitRenewalSignal(t, accepted["pool-a"], "following scan did not admit renewal")
	waitPoolRenewalIdle(t, a)
	waitPoolRenewalIdle(t, b)
	if r.count("pool-a") != 4 || r.maximum.Load() != 1 {
		t.Fatalf("following pool trigger was not serial: calls=%d maximum=%d", r.count("pool-a"), r.maximum.Load())
	}
}
