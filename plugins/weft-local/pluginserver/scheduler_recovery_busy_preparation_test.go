package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type schedulerParkedHydration struct {
	inner                    executor.Hydrator
	entered, release, exited chan struct{}
	once                     sync.Once
	cancelled                chan struct{}
	finishCancel             <-chan struct{}
}

func (p *schedulerParkedHydration) Hydrate(ctx context.Context, values map[string]any) (*executor.Quest, error) {
	quest, err := p.inner.Hydrate(ctx, values)
	if err != nil {
		return nil, err
	}
	first := false
	p.once.Do(func() { first = true; close(p.entered) })
	if !first {
		return quest, nil
	}
	defer close(p.exited)
	select {
	case <-p.release:
		return quest, nil
	case <-ctx.Done():
		if p.cancelled != nil {
			close(p.cancelled)
		}
		if p.finishCancel != nil {
			<-p.finishCancel
		}
		return nil, ctx.Err()
	}
}
func schedulerParkHydration(h *schedulerHostFixture) *schedulerParkedHydration {
	p := &schedulerParkedHydration{inner: h.deps.Hydration.Hydrator, entered: make(chan struct{}), release: make(chan struct{}), exited: make(chan struct{})}
	h.deps.Hydration = &dispatch.DispatchDeps{Hydrator: p}
	return p
}
func schedulerWait(t *testing.T, ch <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(8 * time.Second):
		t.Fatalf("missing barrier: %s", name)
	}
}
func schedulerAssertRecovered(t *testing.T, h *schedulerHostFixture, run, task string) {
	t.Helper()
	var status string
	if e := h.f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", run).Scan(&status); e != nil || status != "pending" {
		t.Fatalf("unrelated expired B not recovered: status=%s error=%v", status, e)
	}
	h.f.assertLifecycle(t, task, "todo", "")
}

// expiryFixtureWorkspaceKind selects the non-managed kind whose expired
// scheduler run is re-dispatched. Project-root is that kind; an expired tmpdir
// run is held for its retained allocation instead
// (TestSchedulerRecoveryHoldsExpiredTmpdirRun).
func expiryFixtureWorkspaceKind(nonManaged bool) string {
	if nonManaged {
		return daemonproto.ExternalEffectWorkspaceProject
	}
	return ""
}

func schedulerExpiryWorker(t *testing.T, f *redispatchFixture, kind string) (*daemonWorkerBackend, daemonproto.WorkerLeaseResult) {
	t.Helper()
	backend, lease := schedulerHostWorkerWithKind(t, f, kind, false)
	if kind == "" {
		// Model a historical unlabelled grant with no durable origin.
		fixtureWithoutEffectOrigin(t, f.store, lease.LeaseToken)
	}
	return backend, lease
}

func schedulerAssertEffectHeld(t *testing.T, f *redispatchFixture, lease daemonproto.WorkerLeaseResult, wantStatus model.TaskStatus) {
	t.Helper()
	var state, disposition, reason, generation string
	err := f.store.DB().QueryRow(`SELECT status, external_effect_recovery_state, external_effect_recovery_reason,
		CAST(json_extract(external_effect_recovery_grant, "$.Generation") AS TEXT)
		FROM task_queue WHERE id=? AND task_id=? AND run_id=?`, lease.LeaseToken, lease.TaskID, lease.Run.RunID).
		Scan(&state, &disposition, &reason, &generation)
	if err != nil || state != "leased" || disposition != "held" || reason != "runtime_origin_unverified" || generation != lease.LeaseGeneration {
		t.Fatalf("expired grant custody: %s/%s/%s/%s, want leased/held/runtime_origin_unverified/%s: %v", state, disposition, reason, generation, lease.LeaseGeneration, err)
	}
	f.assertLifecycle(t, lease.TaskID, wantStatus, "host-worker")
}

func TestSchedulerProducer_BusyPreparationDoesNotBlockDueRecovery(t *testing.T) {
	testEffectExpiryVariants(t, testSchedulerBusyPreparationDoesNotBlockDueRecovery)
}

func testSchedulerBusyPreparationDoesNotBlockDueRecovery(t *testing.T, nonManaged bool) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	f := newRedispatchFixture(t)
	btask := f.createTask(t, "unrelated expired worker")
	h := newSchedulerHostFixture(t, f)
	if e := h.producer(t).Pass(t.Context()); e != nil {
		t.Fatal(e)
	}
	_, b := schedulerExpiryWorker(t, f, expiryFixtureWorkspaceKind(nonManaged))
	if _, e := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE run_id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), b.Run.RunID); e != nil {
		t.Fatal(e)
	}
	atask := f.createTask(t, "parked direct preparation")
	backend := h.backend(t)
	contract, e := backend.SchedulerDispatchContract(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	request := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: uuid.NewString(), ProviderNamespace: contract.ProviderNamespace, RepoRoot: h.root, ProducerID: "direct-preparer", Window: daemonproto.FrontierWindow{IDs: []string{f.releaseID}}}
	request.RequestDigest, e = daemonproto.SchedulerLeaseRequestDigest(request)
	if e != nil {
		t.Fatal(e)
	}
	slot, _, e := h.deps.AdmissionJournal.ReserveSchedulerCapacity(t.Context(), request, 2)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = h.deps.AdmissionJournal.MarkSchedulerLeaseIntent(t.Context(), slot); e != nil {
		t.Fatal(e)
	}
	selected, e := backend.AcquireSchedulerLease(t.Context(), request)
	if e != nil || selected.Grant == nil || selected.Grant.Item.Key != atask {
		t.Fatalf("A grant: %+v %v", selected, e)
	}
	parked := schedulerParkHydration(h)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		prepared, e := dispatch.NewService(h.deps).PrepareSchedulerDispatch(ctx, dispatch.EnqueueInput{Executor: "engine"}, selected, h.deps.BootConfig)
		if prepared != nil {
			prepared.FinalizeSession(ctx)
		}
		done <- e
	}()
	t.Cleanup(func() { cancel(); <-done })
	schedulerWait(t, parked.entered, "A hydration")
	before, e := h.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), request.ReservationID)
	if e != nil {
		t.Fatal(e)
	}
	_, e = dispatch.NewService(h.deps).ReconcileScheduler(t.Context(), backend, contract)
	var progress interface{ PreparationInProgress() bool }
	if !errors.As(e, &progress) || !progress.PreparationInProgress() {
		t.Errorf("busy preparation not typed: %T %v", e, e)
	}
	var operation *dispatch.SchedulerRecoveryError
	if !errors.As(e, &operation) || operation.ReservationID != request.ReservationID {
		t.Errorf("busy diagnostic attributed to another occurrence: %+v", operation)
	}
	if nonManaged {
		schedulerAssertRecovered(t, h, b.Run.RunID, btask)
	} else {
		schedulerAssertEffectHeld(t, f, b, "claimed")
	}
	after, e := h.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), request.ReservationID)
	if e != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("busy A changed: before=%+v after=%+v error=%v", before, after, e)
	}
	f.assertLifecycle(t, atask, "claimed", schedulerAgentID)
	select {
	case <-parked.exited:
		t.Fatal("recovery cancelled A")
	default:
	}
}

func TestSchedulerProducer_RunRecoversDuringPreparation(t *testing.T) {
	testEffectExpiryVariants(t, testSchedulerRunRecoversDuringPreparation)
}

func testSchedulerRunRecoversDuringPreparation(t *testing.T, nonManaged bool) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	for _, name := range []string{"recovery", "shutdown_join", "interval_recovery"} {
		stop := name == "shutdown_join"
		t.Run(name, func(t *testing.T) {
			f := newRedispatchFixture(t)
			btask := f.createTask(t, "live B before preparation")
			h := newSchedulerHostFixture(t, f)
			if e := h.producer(t).Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			var b daemonproto.WorkerLeaseResult
			if name != "interval_recovery" {
				_, b = schedulerExpiryWorker(t, f, expiryFixtureWorkspaceKind(nonManaged))
			}
			atask := f.createTask(t, "A owned by Run")
			parked := schedulerParkHydration(h)
			var finishCancel chan struct{}
			var releaseCancellation sync.Once
			if stop {
				finishCancel = make(chan struct{})
				parked.cancelled = make(chan struct{})
				parked.finishCancel = finishCancel
			}
			clock := newSchedulerControllerClock()
			expiry := clock.Now().Add(2 * time.Second)
			if _, e := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE task_id=? AND status='leased'", timefmt.Format(expiry), btask); e != nil {
				t.Fatal(e)
			}
			provider, e := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(h.root))
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { _ = provider.Close() })
			dueBackend, e := newDaemonSchedulerBackend(provider)
			if e != nil {
				t.Fatal(e)
			}
			dueBackend.store = &schedulerClockStore{SQLiteStore: f.store, now: clock.Now}
			h.registry.Register("daemon", daemonproto.MethodSchedulerDispatchReconcile, dueBackend.handleSchedulerDispatchReconcile)
			observations := make(chan struct{}, 32)
			var traceMu sync.Mutex
			acquires := 0
			h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodSchedulerLease {
					request, err := daemonproto.DecodeSchedulerLeaseParams(raw)
					if err != nil {
						return nil, err
					}
					if request.Action == "acquire" {
						traceMu.Lock()
						acquires++
						traceMu.Unlock()
					}
				}
				result, e := h.registry.HandleRequest(ctx, "run-busy", "daemon", method, raw)
				if method == daemonproto.MethodSchedulerDispatchReconcile {
					select {
					case observations <- struct{}{}:
					default:
					}
				}
				return result, schedulerResponseEvidence(e)
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			maxConcurrent, interval := 2, time.Hour
			if name == "interval_recovery" {
				maxConcurrent, interval = 3, time.Second
			}
			p, e := daemon.NewProducer(daemon.Config{MaxConcurrent: maxConcurrent, DispatchInterval: interval, DrainTimeout: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(h.deps), Backend: h.backend(t), Scope: weftlocal.NewSDLCScopeProvider(f.store), Clock: clock})
			if e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			joined := make(chan struct{})
			go func() { defer close(joined); done <- p.Run(ctx) }()
			t.Cleanup(func() {
				if finishCancel != nil {
					releaseCancellation.Do(func() { close(finishCancel) })
				}
				cancel()
				schedulerWait(t, joined, "Run joined")
			})
			schedulerWait(t, parked.entered, "Run's A hydration")
			if err := p.Pass(ctx); !errors.Is(err, daemon.ErrProducerRunning) {
				t.Fatalf("concurrent driver admitted: %v", err)
			}
			if schedulerSubmissionGoroutines() != 1 {
				t.Fatal("Run does not own exactly one invocation")
			}
			if stop {
				cancel()
				schedulerWait(t, parked.cancelled, "task cancellation delivered")
				select {
				case <-joined:
					releaseCancellation.Do(func() { close(finishCancel) })
					t.Fatal("Run returned before its hydration callback joined")
				default:
				}
				releaseCancellation.Do(func() { close(finishCancel) })
				schedulerWait(t, joined, "stop joins task")
				schedulerWait(t, parked.exited, "hydration exited before Run return")
				if e = <-done; e != nil {
					t.Fatal(e)
				}
				f.assertLifecycle(t, atask, "todo", "")
				return
			}
			if name == "interval_recovery" {
				// Run discovered B only while queued. Its new worker grant and
				// future expiry appear after A parks; the interval must discover E.
				_, b = schedulerExpiryWorker(t, f, expiryFixtureWorkspaceKind(nonManaged))
				if _, err := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE run_id=?", timefmt.Format(expiry), b.Run.RunID); err != nil {
					t.Fatal(err)
				}
				f.createTask(t, "new work must wait while the owned invocation is parked")
				for len(clock.resets) > 0 {
					<-clock.resets
				}
				if !clock.advance(clock.Now().Add(time.Second)) {
					t.Fatal("interval timer was not armed")
				}
				select {
				case <-clock.resets:
				case <-time.After(time.Second):
					t.Fatal("interval recovery not serviced")
				}
				traceMu.Lock()
				count := acquires
				traceMu.Unlock()
				if count != 1 || schedulerSubmissionGoroutines() != 1 {
					t.Fatalf("interval spawned new invocation/Lease while preparing: %d", count)
				}
			}
			// Only Run's actual timer, on the same timeline as the native store,
			// may initiate this recovery. No SQL expiry rewrite after A is parked.
			for len(clock.resets) > 0 {
				<-clock.resets
			}
			if !clock.advance(expiry.Add(time.Nanosecond)) {
				t.Fatal("producer did not arm B's due timer")
			}
			select {
			case <-clock.resets:
			case <-time.After(time.Second):
				t.Fatal("Run did not service reconciliation while preparing A")
			}

			if nonManaged {
				schedulerAssertRecovered(t, h, b.Run.RunID, btask)
			} else {
				schedulerAssertEffectHeld(t, f, b, "claimed")
			}
			if clock.advance(clock.Now().Add(10 * time.Millisecond)) {
				t.Fatal("completed discovery retained an expired next-due wake and busy-spins")
			}
			f.assertLifecycle(t, atask, "claimed", schedulerAgentID)
			select {
			case <-parked.exited:
				t.Fatal("due servicing unblocked A")
			default:
			}
			if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 2 {
				t.Fatalf("owned quota=%d %v", n, e)
			}
		})
	}
}

func TestSchedulerProducer_SubmissionInvocationGuard(t *testing.T) {
	for _, parkedMethod := range []string{daemonproto.MethodSchedulerLease, daemonproto.MethodSchedulerDispatchTransfer, "enqueue"} {
		t.Run(parkedMethod, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "invocation owns pre-publication source")
			h := newSchedulerHostFixture(t, f)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				response, e := h.registry.HandleRequest(ctx, "guard-owner", "daemon", method, raw)
				if e == nil && method == parkedMethod && (method != daemonproto.MethodSchedulerDispatchTransfer || schedulerOwnershipTransfer(t, method, raw)) {
					acquire := true
					if method == daemonproto.MethodSchedulerLease {
						request, de := daemonproto.DecodeSchedulerLeaseParams(raw)
						if de != nil {
							return nil, de
						}
						acquire = request.Action == "acquire"
					}
					if acquire {
						once.Do(func() { close(entered) })
						select {
						case <-release:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
				}
				return response, schedulerResponseEvidence(e)
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- h.producer(t).Pass(ctx) }()
			t.Cleanup(func() { cancel(); <-done })
			schedulerWait(t, entered, "granted reply parked")
			before, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
			if e != nil || len(before) != 1 {
				t.Fatalf("owner slot: %+v %v", before, e)
			}
			taskBefore, e := f.store.GetTask(t.Context(), task)
			if e != nil {
				t.Fatal(e)
			}
			contract, e := h.backend(t).SchedulerDispatchContract(t.Context())
			if e != nil {
				t.Fatal(e)
			}
			_, e = dispatch.NewService(h.deps).ReconcileScheduler(t.Context(), h.backend(t), contract)
			var pending *dispatch.SchedulerPreparationInProgressError
			if !errors.As(e, &pending) {
				t.Errorf("active R is not pending: %v", e)
			}
			if parkedMethod != daemonproto.MethodSchedulerLease {
				record, err := h.deps.AdmissionJournal.SchedulerAdmission(t.Context(), before[0])
				if err != nil {
					t.Fatal(err)
				}
				state, err := h.deps.AdmissionJournal.ReadSubmission(t.Context(), record)
				if err != nil {
					t.Fatal(err)
				}
				if state.Provider == nil || state.Provider.Binding.PreparationID == "" {
					t.Fatal("fixture did not publish real preparation identity")
				}
				if pending == nil || pending.PreparationID != state.Provider.Binding.PreparationID {
					t.Errorf("published busy preparation identity lost: %+v", pending)
				}
			}

			after, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
			if e != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("recovery stole active invocation: before=%+v after=%+v error=%v", before, after, e)
			}
			f.assertLifecycle(t, task, taskBefore.Status, taskBefore.ClaimedBy)
		})
	}
}

// Only the time source is adapted: the real provider decoder, store transaction,
// expiry fence and audited release callback are unchanged.
type schedulerClockStore struct {
	*sqlite.SQLiteStore
	now func() time.Time
}

func (s *schedulerClockStore) ReconcileSchedulerDispatch(ctx context.Context, p daemonproto.SchedulerDispatchReconcileParams, _ func() time.Time, release storage.SchedulerDispatchRelease) (daemonproto.SchedulerDispatchReconcileResult, error) {
	return s.SQLiteStore.ReconcileSchedulerDispatch(ctx, p, s.now, release)
}

type schedulerControllerClock struct {
	mu        sync.Mutex
	now       time.Time
	timers    []*schedulerControllerTimer
	resets    chan struct{}
	resetHook func()
}
type schedulerControllerTimer struct {
	clock  *schedulerControllerClock
	ch     chan time.Time
	at     time.Time
	active bool
}

func newSchedulerControllerClock() *schedulerControllerClock {
	return &schedulerControllerClock{now: time.Now().UTC(), resets: make(chan struct{}, 64)}
}
func (c *schedulerControllerClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *schedulerControllerClock) NewTimer(d time.Duration) daemon.ProducerTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := &schedulerControllerTimer{clock: c, ch: make(chan time.Time, 1), at: c.now.Add(d), active: true}
	c.timers = append(c.timers, v)
	return v
}
func (t *schedulerControllerTimer) Chan() <-chan time.Time { return t.ch }
func (t *schedulerControllerTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	old := t.active
	t.active = false
	return old
}
func (t *schedulerControllerTimer) Reset(d time.Duration) bool {
	c := t.clock
	c.mu.Lock()
	old := t.active
	t.active = true
	t.at = c.now.Add(d)
	hook := c.resetHook
	select {
	case c.resets <- struct{}{}:
	default:
	}
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	return old
}

func (c *schedulerControllerClock) advance(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
	fired := false
	for _, t := range c.timers {
		if t.active && !now.Before(t.at) {
			t.active = false
			t.ch <- now
			fired = true
		}
	}
	return fired
}

func schedulerSubmissionGoroutines() int {
	stack := make([]byte, 1<<20)
	n := runtime.Stack(stack, true)
	return strings.Count(string(stack[:n]), "(*Producer).runSubmission(")
}
func schedulerJoinSubmission(t *testing.T) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for schedulerSubmissionGoroutines() != 0 {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("owned submission task did not exit")
		}
	}
}
func TestSchedulerProducer_ControllerCompletionAndDue(t *testing.T) {
	for _, order := range []string{"completion_first", "due_first", "completion_only"} {
		t.Run(order, func(t *testing.T) {
			f := newRedispatchFixture(t)
			first := f.createTask(t, "first accepted invocation")
			h := newSchedulerHostFixture(t, f)
			parked := schedulerParkHydration(h)
			clock := newSchedulerControllerClock()
			resetEntered, resetRelease := make(chan struct{}), make(chan struct{})
			var resetOnce, releaseReset sync.Once
			clock.resetHook = func() { resetOnce.Do(func() { close(resetEntered); <-resetRelease }) }
			accepted, reply := make(chan struct{}), make(chan struct{})
			secondAccepted := make(chan struct{})
			var replyOnce sync.Once
			var mu sync.Mutex
			var trace []string
			enqueues := 0
			h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				mu.Lock()
				trace = append(trace, method)
				mu.Unlock()
				response, e := h.registry.HandleRequest(ctx, "completion-order", "daemon", method, raw)
				if e == nil && method == "enqueue" {
					mu.Lock()
					enqueues++
					n := enqueues
					mu.Unlock()
					switch n {
					case 1:
						close(accepted)
						select {
						case <-reply:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					case 2:
						close(secondAccepted)
					}
				}
				return response, schedulerResponseEvidence(e)
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			p, e := daemon.NewProducer(daemon.Config{MaxConcurrent: 2, DispatchInterval: time.Hour, DrainTimeout: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(h.deps), Backend: h.backend(t), Scope: weftlocal.NewSDLCScopeProvider(f.store), Clock: clock})
			if e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithCancel(t.Context())
			joined := make(chan struct{})
			var runErr error
			go func() { defer close(joined); runErr = p.Run(ctx) }()
			t.Cleanup(func() {
				cancel()
				releaseReset.Do(func() { close(resetRelease) })
				replyOnce.Do(func() { close(reply) })
				schedulerWait(t, joined, "controller joined")
			})
			schedulerWait(t, parked.entered, "first hydration")
			schedulerWait(t, resetEntered, "controller select preparation")
			second := f.createTask(t, "second ready after first reserved")
			close(parked.release)
			schedulerWait(t, accepted, "native acceptance held before response")
			if schedulerSubmissionGoroutines() != 1 {
				t.Fatal("not exactly one owned submission")
			}
			mu.Lock()
			marker := len(trace)
			mu.Unlock()
			fire := func() {
				if !clock.advance(clock.Now().Add(time.Hour)) {
					t.Fatal("timer not armed")
				}
			}
			if order == "due_first" {
				fire()
			}
			replyOnce.Do(func() { close(reply) })
			schedulerJoinSubmission(t) // result is buffered and done is closed; controller is still held.
			if order == "completion_first" {
				fire()
			}
			releaseReset.Do(func() { close(resetRelease) })
			schedulerWait(t, secondAccepted, "second admission after recovery")
			cancel()
			schedulerWait(t, joined, "all tasks joined on stop")
			if runErr != nil {
				t.Fatal(runErr)
			}
			mu.Lock()
			later := append([]string(nil), trace[marker:]...)
			mu.Unlock()
			seenRecovery := false
			for _, method := range later {
				if method == daemonproto.MethodSchedulerDispatchReconcile {
					seenRecovery = true
				}
				if method == daemonproto.MethodSchedulerLease && !seenRecovery {
					t.Fatalf("frontier Lease preceded due reconciliation: %v", later)
				}
			}
			if !seenRecovery {
				t.Fatalf("ready result/timer bypassed recovery: %v", later)
			}
			var queued int
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id IN (?,?) AND status='pending'", first, second).Scan(&queued); e != nil || queued != 2 {
				t.Fatalf("completion lost accepted identity: queued=%d %v", queued, e)
			}
			if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 2 {
				t.Fatalf("accepted quota retired at shutdown: %d %v", n, e)
			}
			if schedulerSubmissionGoroutines() != 0 {
				t.Fatal("controller leaked a submission task")
			}
		})
	}
}
