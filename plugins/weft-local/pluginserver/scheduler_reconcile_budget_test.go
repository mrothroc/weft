package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestSchedulerProducer_ReconcileTotalBudget(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		name := "unknown"
		if accepted {
			name = "accepted_late_ack"
		}
		t.Run(name, func(t *testing.T) { schedulerReconcileBudget(t, accepted) })
	}
}
func schedulerReconcileBudget(t *testing.T, accepted bool) {
	f := newRedispatchFixture(t)
	task := f.createTask(t, "total recovery budget")
	h := newSchedulerHostFixture(t, f)
	h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
		if method == hostproto.MethodEnqueue {
			return nil, errors.New("submission delivery unknown")
		}
		r, e := h.registry.HandleRequest(ctx, "budget-seed", "daemon", method, p)
		return r, schedulerResponseEvidence(e)
	}, func() []string { return []string{"engine"} })
	h.deps.Enqueuer = h.queue
	if e := h.producer(t).Pass(t.Context()); e == nil {
		t.Fatal("missing uncertain submission")
	}
	slots, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
	if e != nil || len(slots) != 1 {
		t.Fatalf("uncertain seed: %v %v", slots, e)
	}
	old := slots[0]
	caller := newFixtureDeadline(context.WithValue(t.Context(), schedulerBudgetValue{}, "preserved"), time.Second)
	defer caller.stop()
	ctx := reconcileFixtureContext(t, caller, true)
	deadline := caller.cutoff
	var mu sync.Mutex
	var deadlines []time.Time
	var missingValue bool
	observedDeadline := false
	calls := 0
	h.queue = mcp.NewProtocolEnqueuer(func(child context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
		d, ok := child.Deadline()
		if !ok {
			d = time.Time{}
		}
		mu.Lock()
		deadlines = append(deadlines, d)
		missingValue = missingValue || child.Value(schedulerBudgetValue{}) != "preserved"
		mu.Unlock()
		if method == hostproto.MethodEnqueue {
			calls++
			if accepted {
				response, err := h.registry.HandleRequest(child, "budget-late-acceptance", "daemon", method, p)
				if err != nil {
					return response, schedulerResponseEvidence(err)
				}
				expireReconcileFixture(t, caller, child)
				observedDeadline = errors.Is(child.Err(), context.DeadlineExceeded)
				return response, nil
			}
			expireReconcileFixture(t, caller, child)
			observedDeadline = errors.Is(child.Err(), context.DeadlineExceeded)
			return nil, child.Err()
		}
		r, e := h.registry.HandleRequest(child, "budget-recovery", "daemon", method, p)
		return r, schedulerResponseEvidence(e)
	}, func() []string { return []string{"engine"} })
	h.deps.Enqueuer = h.queue
	contract, e := h.backend(t).SchedulerDispatchContract(ctx)
	if e != nil {
		t.Fatal(e)
	}
	_, e = dispatch.NewService(h.deps).ReconcileScheduler(ctx, h.backend(t), contract)
	if !errors.Is(e, dispatch.ErrSchedulerRecoveryPending) {
		t.Errorf("budget exhaustion not typed incomplete: %v", e)
	}
	if !observedDeadline || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("recovery callback did not exhaust the caller total deadline")
	}
	if calls != 1 {
		t.Fatalf("unexpected new submission attempts: %d", calls)
	}
	mu.Lock()
	defer mu.Unlock()
	if missingValue {
		t.Error("cleanup lost captured context values")
	}
	for _, d := range deadlines {
		if d.IsZero() || d.After(deadline) {
			t.Errorf("reconciliation reset its total deadline: %s > %s", d, deadline)
		}
	}
	now, e := h.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), old.Request.ReservationID)
	if e != nil || now.RetiredAt != nil || now.RunID != old.RunID || now.ProviderAdmissionKey != old.ProviderAdmissionKey {
		t.Fatalf("budget erased uncertainty: %+v %v", now, e)
	}
	var queued int
	if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil {
		t.Fatal(e)
	}
	want := 0
	if accepted {
		want = 1
	}
	if queued != want {
		t.Fatalf("budget changed accepted queue facts: got=%d want=%d", queued, want)
	}
}

type schedulerBudgetValue struct{}

func TestSchedulerProducer_ReconcileDiscoveryBudget(t *testing.T) {
	f := newRedispatchFixture(t)
	h := newSchedulerHostFixture(t, f)
	caller := newFixtureDeadline(t.Context(), 3*time.Second)
	defer caller.stop()
	var entered, finished bool
	h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodSchedulerDispatchReconcile {
			entered = true
			expireReconcileFixture(t, caller, ctx)
			finished = true
			return nil, ctx.Err()
		}
		r, e := h.registry.HandleRequest(ctx, "budget-discovery", "daemon", method, p)
		return r, schedulerResponseEvidence(e)
	}, func() []string { return []string{"engine"} })
	h.deps.Enqueuer = h.queue
	e := h.producer(t).Pass(reconcileFixtureContext(t, caller, false))
	if !errors.Is(e, dispatch.ErrSchedulerRecoveryPending) || !entered || !finished {
		t.Fatalf("discovery not joined/incomplete: entered=%v finished=%v err=%v", entered, finished, e)
	}
	if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 0 {
		t.Fatalf("selected after incomplete recovery: %d %v", n, e)
	}
}

type schedulerWriteBudgetBackend struct {
	dispatch.SchedulerBackend
	store             *sqlite.SQLiteStore
	entered, finished chan struct{}
	observedDeadline  time.Time
	expire            func(context.Context)
}

func (b *schedulerWriteBudgetBackend) ReconcileSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams) (daemonproto.SchedulerDispatchReconcileResult, error) {
	return b.store.ReconcileSchedulerDispatch(ctx, p, time.Now, func(child context.Context, _ storage.Store, _, _ string) error {
		close(b.entered)
		defer close(b.finished)
		var ok bool
		b.observedDeadline, ok = child.Deadline()
		if !ok {
			return errors.New("recovery writer has no total deadline")
		}
		b.expire(child)
		return child.Err()
	})
}

func TestSchedulerProducer_ReconcileWriterBudget(t *testing.T) {
	testEffectExpiryVariants(t, testSchedulerReconcileWriterBudget)
}

func testSchedulerReconcileWriterBudget(t *testing.T, nonManaged bool) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	f := newRedispatchFixture(t)
	f.createTask(t, "blocked native recovery writer")
	h := newSchedulerHostFixture(t, f)
	if e := h.producer(t).Pass(t.Context()); e != nil {
		t.Fatal(e)
	}
	_, lease := schedulerExpiryWorker(t, f, expiryFixtureWorkspaceKind(nonManaged))
	schedulerPolicyExpire(t, f, lease.Run.RunID)
	cold := producerSecondConnection(t, f)
	caller := newFixtureDeadline(t.Context(), 3*time.Second)
	defer caller.stop()
	backend := &schedulerWriteBudgetBackend{SchedulerBackend: h.backend(t), store: cold.store, entered: make(chan struct{}), finished: make(chan struct{}),
		expire: func(ctx context.Context) { expireReconcileFixture(t, caller, ctx) }}
	contract, e := backend.SchedulerDispatchContract(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	ctx := reconcileFixtureContext(t, caller, false)
	_, e = dispatch.NewService(h.deps).ReconcileScheduler(ctx, backend, contract)
	if !nonManaged {
		if e != nil {
			t.Fatalf("reconciling an effect hold: %v", e)
		}
		select {
		case <-backend.entered:
			t.Fatal("effect-held grant entered the claim-release callback")
		default:
		}
		schedulerAssertEffectHeld(t, f, lease, "claimed")
		if n, err := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); err != nil || n != 1 {
			t.Fatalf("effect hold freed outstanding capacity: %d %v", n, err)
		}
		return
	}
	if !errors.Is(e, dispatch.ErrSchedulerRecoveryPending) {
		t.Fatalf("blocked writer not typed incomplete: %v", e)
	}
	deadline, _ := ctx.Deadline()
	if !backend.observedDeadline.Equal(deadline) {
		t.Errorf("native recovery writer reset/lost original deadline: %s != %s", backend.observedDeadline, deadline)
	}
	select {
	case <-backend.entered:
	default:
		t.Fatal("native recovery callback not reached")
	}
	select {
	case <-backend.finished:
	default:
		t.Fatal("provider recovery call outlived return")
	}
	var status, generation string
	if e = f.store.DB().QueryRow("SELECT status,CAST(lease_generation AS TEXT) FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&status, &generation); e != nil {
		t.Fatal(e)
	}
	if status != "leased" || generation != lease.LeaseGeneration {
		t.Fatalf("budget committed partial recovery: %s/%s", status, generation)
	}
	if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 1 {
		t.Fatalf("budget freed unknown ownership: %d %v", n, e)
	}
	healthy := newSchedulerHostFixture(t, cold)
	if e = healthy.producer(t).Pass(t.Context()); e != nil {
		t.Fatal(e)
	}
	f.assertLifecycle(t, lease.TaskID, "todo", "")
}

type schedulerPagedBudgetBackend struct {
	dispatch.SchedulerBackend
	deadline  time.Time
	calls     int
	deadlines []time.Time
	expire    func(context.Context)
}

func (b *schedulerPagedBudgetBackend) ReconcileSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams) (daemonproto.SchedulerDispatchReconcileResult, error) {
	b.calls++
	d, ok := ctx.Deadline()
	b.deadlines = append(b.deadlines, d)
	if !ok || d.After(b.deadline) {
		return daemonproto.SchedulerDispatchReconcileResult{}, errors.New("page reset original recovery budget")
	}
	if b.calls == 2 {
		b.expire(ctx)
		return daemonproto.SchedulerDispatchReconcileResult{}, ctx.Err()
	}
	p.Limit = 1
	return b.SchedulerBackend.ReconcileSchedulerDispatch(ctx, p)
}
func TestSchedulerProducer_ReconcilePagedBudget(t *testing.T) {
	f := newRedispatchFixture(t)
	f.createTask(t, "first real page")
	f.createTask(t, "second real page")
	h := newSchedulerHostFixture(t, f)
	producer, e := daemon.NewProducer(daemon.Config{MaxConcurrent: 2, DispatchInterval: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(h.deps), Backend: h.backend(t), Scope: weftlocal.NewSDLCScopeProvider(f.store)})
	if e != nil {
		t.Fatal(e)
	}
	if e = producer.Pass(t.Context()); e != nil {
		t.Fatal(e)
	}
	contract, e := h.backend(t).SchedulerDispatchContract(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	caller := newFixtureDeadline(t.Context(), 3*time.Second)
	defer caller.stop()
	ctx := reconcileFixtureContext(t, caller, false)
	deadline, _ := ctx.Deadline()
	backend := &schedulerPagedBudgetBackend{SchedulerBackend: h.backend(t), deadline: deadline,
		expire: func(ctx context.Context) { expireReconcileFixture(t, caller, ctx) }}
	_, e = dispatch.NewService(h.deps).ReconcileScheduler(ctx, backend, contract)
	if !errors.Is(e, dispatch.ErrSchedulerRecoveryPending) || backend.calls != 2 {
		t.Fatalf("paged recovery not bounded/incomplete: calls=%d err=%v", backend.calls, e)
	}
	for _, d := range backend.deadlines {
		if !d.Equal(deadline) {
			t.Errorf("per-page recovery deadline changed: %s != %s", d, deadline)
		}
	}
	if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 2 {
		t.Fatalf("incomplete page retired/admitted work: %d %v", n, e)
	}
}

func reconcileFixtureContext(t *testing.T, caller context.Context, allowCleanup bool) context.Context {
	t.Helper()
	return execproc.WithTimeoutSource(caller, nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		if allowCleanup && arm.Owner == "dispatch-detached-cleanup" {
			deadline, _ := caller.Deadline()
			if now := time.Now(); !deadline.After(now) || arm.Duration <= 0 || now.Add(arm.Duration).Sub(deadline) > 2*time.Millisecond {
				t.Errorf("detached cleanup exceeded absolute reconcile cutoff %s: %+v", deadline, arm)
			}
			t.Logf("detached cleanup retained cutoff=%s requested=%s", deadline, arm.Duration)
			return nil
		}
		t.Errorf("earlier caller budget unexpectedly armed %+v", arm)
		return nil
	})
}

func expireReconcileFixture(t *testing.T, caller *fixtureDeadline, child context.Context) {
	t.Helper()
	start := time.Now()
	caller.expire()
	select {
	case <-child.Done():
		t.Logf("reconcile caller expired at cutoff=%s child_done=%s err=%v", caller.cutoff, time.Since(start), child.Err())
		if child.Err() != context.DeadlineExceeded {
			t.Errorf("reconcile callback origin changed: %v", child.Err())
		}
	case <-time.After(5 * time.Second):
		t.Error("reconcile callback did not observe its original caller expiry")
	}
}
