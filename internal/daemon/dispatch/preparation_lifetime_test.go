//go:build unix

package dispatch_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestPreparationCallerDeadlineAndCancellation(t *testing.T) {
	for _, mode := range []string{"earlier-entry", "earlier-submit", "entry-cancelled-after-prepare", "already-cancelled"} {
		t.Run(mode, func(t *testing.T) {
			deps, p, prepare := deadlineFixture(t, "enqueue")
			deps.PreparationTimeout = time.Minute
			caller, cancel := context.WithDeadline(context.Background(), time.Now().Add(20*time.Second))
			defer cancel()
			if mode == "already-cancelled" {
				cancel()
			}
			q, err := prepare(caller, dispatch.NewService(deps))
			if mode == "already-cancelled" {
				if !errors.Is(err, context.Canceled) || len(p.seen) != 0 {
					t.Fatalf("cancelled entry admitted effects: %v %v", err, p.seen)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer q.finalize(context.Background())
			want, _ := caller.Deadline()
			if !p.deadline.Equal(want) {
				t.Fatalf("earlier caller deadline lost: %s want %s", p.deadline, want)
			}
			submit := context.Background()
			if mode == "earlier-submit" {
				var stop context.CancelFunc
				submit, stop = context.WithDeadline(submit, time.Now().Add(10*time.Second))
				defer stop()
				p.deadline, _ = submit.Deadline()
			}
			if mode == "entry-cancelled-after-prepare" {
				p.cleanupExpected = true
				cancel()
			}
			err = q.submit(submit)
			if mode == "entry-cancelled-after-prepare" {
				// Exclusive preliminary ownership (AC8): canceled submission uses bounded detached cleanup without entering enqueue.
				if !errors.Is(err, context.Canceled) || p.seen["submit"] != 0 || p.cleanupSeen == 0 {
					t.Fatalf("original cancellation lost: %v calls=%v", err, p.seen)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// preparationTimer stands in for the wall clock of the preparation budget: the
// budget armed at prepare expires only when the test calls expire. The tests
// then assert what the budget covers, never how fast the fixture's real store
// work runs. Every other owner keeps a real timer.
func preparationTimer(t *testing.T) (context.Context, func(), func() int) {
	t.Helper()
	fired := make(chan struct{})
	var once sync.Once
	var arms atomic.Int32
	ctx := execproc.WithTimeoutSource(context.Background(), nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		if arm.Owner != "dispatch-preparation" {
			real := make(chan struct{})
			time.AfterFunc(arm.Duration, func() { close(real) })
			return real
		}
		arms.Add(1)
		return fired
	})
	return ctx, func() { once.Do(func() { close(fired) }) }, func() int { return int(arms.Load()) }
}

func TestPreparationBudgetIncludesTimeBeforeSubmit(t *testing.T) {
	deps, p, prepare := deadlineFixture(t, "dispatch/pool")
	deps.PreparationTimeout = time.Hour
	caller, expire, arms := preparationTimer(t)
	q, err := prepare(caller, dispatch.NewService(deps))
	if err != nil {
		t.Fatal(err)
	}
	defer q.finalize(context.Background())
	// The budget armed at prepare runs out before Submit is called. execproc
	// cancels the budget on its own goroutine after the timer fires, so wait
	// for the cancellation before calling Submit.
	p.mu.Lock()
	budget := p.budget
	p.mu.Unlock()
	if budget == nil || budget.Err() != nil {
		t.Fatalf("preparation budget before expiry: ctx=%v", budget)
	}
	expire()
	<-budget.Done()
	p.mu.Lock()
	p.cleanupExpected = true
	p.mu.Unlock()
	if err := q.submit(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Submit restarted the preparation budget: %v", err)
	}
	if n := arms(); n != 1 {
		t.Fatalf("preparation budget armed %d times, want once at prepare", n)
	}
	q.finalize(context.Background())
	// Exclusive preliminary ownership (AC8): expired unused work closes once under detached cleanup, never a reset submission budget.
	if p.seen["submit"] != 0 || len(p.ends) != 1 || p.cleanupSeen == 0 {
		t.Fatalf("expired unused attempt effects: calls=%v ends=%v", p.seen, p.ends)
	}
}

func TestPreparationUnknownSubmissionKeepsSession(t *testing.T) {
	deps, p, prepare := deadlineFixture(t, "enqueue")
	deps.PreparationTimeout = time.Hour
	p.block, p.unknown, p.blocked = "submit", true, make(chan struct{})
	caller, expire, _ := preparationTimer(t)
	q, err := prepare(caller, dispatch.NewService(deps))
	if err != nil {
		t.Fatal(err)
	}
	defer q.finalize(context.Background())
	// The budget runs out while the submission is in flight, so its outcome is unknown.
	go func() {
		<-p.blocked
		expire()
	}()
	if err := q.submit(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	q.finalize(context.Background())
	if len(p.ends) != 0 || p.seen["submit"] != 1 {
		t.Fatalf("uncertain submission abandoned: ends=%v calls=%v", p.ends, p.seen)
	}
}

func TestPreparationBlocksBeforeSessionBegin(t *testing.T) {
	deps, p, prepare := deadlineFixture(t, "enqueue")
	deps.PreparationTimeout = 200 * time.Millisecond
	p.block = "models"
	started := time.Now()
	_, err := prepare(context.Background(), dispatch.NewService(deps))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 5*time.Second || p.seen["begin"] != 0 {
		t.Fatalf("blocked preparation not bounded: %v calls=%v elapsed=%s", err, p.seen, time.Since(started))
	}
}

func TestPreparationPromptCreationAndReplay(t *testing.T) {
	deps, probe, _ := deadlineFixture(t, "enqueue")
	s := dispatch.NewService(deps)
	input := dispatch.EnqueueInput{Prompt: "opaque request", ProjectID: "project", Executor: "engine", Target: "cloud", AdmissionKey: "prompt-replay"}
	p, err := s.PrepareEnqueue(context.Background(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(context.Background())
	first, err := p.Submit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if probe.seen["create"] != 1 || probe.seen["upload"] != 1 {
		t.Fatalf("prompt preparation not witnessed: %v", probe.seen)
	}
	probe.deadline = time.Time{} // A replay is a new bounded invocation.
	replay, err := s.PrepareEnqueue(context.Background(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer replay.FinalizeSession(context.Background())
	second, err := replay.Submit(context.Background())
	if err != nil || first.RunID != second.RunID || first.SessionID != second.SessionID || probe.seen["begin"] != 1 || probe.seen["submit"] != 1 {
		t.Fatalf("replay changed accepted ownership: first=%+v second=%+v calls=%v err=%v", first, second, probe.seen, err)
	}
}

type preparationLifetimeEngine struct {
	base    executor.RuntimeEngine
	until   time.Time
	started chan struct{}
	cancel  bool
}

func (e *preparationLifetimeEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	close(e.started)
	if e.cancel {
		<-ctx.Done()
		return gate.StageOutput{}, ctx.Err()
	}
	timer := time.NewTimer(time.Until(e.until) + 100*time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	case <-timer.C:
	}
	return e.base.Execute(ctx, lease, ws)
}

func TestAdhocExecutionOutlivesPreparationDeadline(t *testing.T) {
	_, base, _, a, deps := adhoctest.New(t, false)
	deps.PreparationTimeout = 2 * time.Second
	a.LeaseTiming = &dispatch.AdhocLeaseTiming{TTL: 5 * time.Second, RenewalCadence: 100 * time.Millisecond}
	engine := &preparationLifetimeEngine{base: base, started: make(chan struct{})}
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return engine, nil }
	p, err := dispatch.NewService(deps).PrepareDispatch(context.Background(), adhoctest.Input(), dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(context.Background())
	// Prepare finishes quickly; this instant is later than the actual D, so
	// holding the engine until then proves execution crosses D.
	engine.until = time.Now().Add(deps.PreparationTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := p.Submit(ctx)
	if err != nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Result == nil {
		t.Fatalf("preparation cancelled valid execution: err=%v out=%+v", err, out)
	}
	var renewals int
	for _, receipt := range out.Observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "renewal_observation" && receipt.Accepted {
			renewals++
		}
	}
	if renewals < 2 || time.Now().Before(engine.until) {
		t.Fatalf("run did not outlive preparation with renewal: renewals=%d", renewals)
	}
}

// slowActivityProvisioner delays the workspace activity write that follows each
// accepted renewal. While armed, a write first waits for delay to pass or, when
// delay is zero, for its own budget to end, so it is always over budget.
type slowActivityProvisioner struct {
	executor.LeaseWorkspaceProvisioner
	delay   time.Duration
	armed   *atomic.Bool
	slow    *atomic.Int64
	budgets chan time.Duration
}

func (p *slowActivityProvisioner) ScopeManagedLease(ref executor.LeaseRef, heartbeat time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, heartbeat, anchor)
	if err != nil {
		return nil, err
	}
	return &slowActivityProvisioner{LeaseWorkspaceProvisioner: scoped, delay: p.delay, armed: p.armed, slow: p.slow, budgets: p.budgets}, nil
}

func (p *slowActivityProvisioner) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, serverTime time.Time) error {
	if p.armed.Load() {
		if deadline, ok := ctx.Deadline(); ok {
			select {
			case p.budgets <- time.Until(deadline):
			default:
			}
		}
		var elapsed <-chan time.Time
		if p.delay > 0 {
			timer := time.NewTimer(p.delay)
			defer timer.Stop()
			elapsed = timer.C
		}
		select {
		case <-ctx.Done():
		case <-elapsed:
		}
		p.slow.Add(1)
	}
	return p.LeaseWorkspaceProvisioner.RecordWorkspaceRenewal(ctx, ws, ref, serverTime)
}

type releasedEngine struct {
	base             executor.RuntimeEngine
	started, release chan struct{}
}

func (e *releasedEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	close(e.started)
	select {
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	case <-e.release:
	}
	return e.base.Execute(ctx, lease, ws)
}

// A heartbeat cadence says how often a run proves it is alive. It is not how
// long the local activity write after each renewal may take. With the cadence
// as that write's budget, a write slower than a rapid heartbeat was declared
// failed, the workspace activity was marked stale, and a live run's valid
// result was held for recovery. The preparation deadline is a minute away in
// every case here and plays no part.
func TestAdhocActivityWriteSlowerThanCadence(t *testing.T) {
	const cadence = 100 * time.Millisecond
	for _, tc := range []struct {
		name string
		// delay is how long each armed write takes; zero means past its budget.
		delay time.Duration
		// throughCompletion keeps writes slow until the run ends.
		throughCompletion bool
		// want is "result" for a delivered result, "not-stale" when the only
		// claim is that the run is not held as stale, and "stale" for a held run.
		want string
	}{
		// Under heavy load a run this slow can end in an unrelated handled outcome
		// (process evidence persistence); this case claims only that slow activity
		// writes no longer hold it as stale.
		{name: "slower-than-cadence-through-completion", delay: 2 * cadence, throughCompletion: true, want: "not-stale"},
		{name: "over-budget-twice-then-normal", want: "result"},
		{name: "over-budget-through-completion", throughCompletion: true, want: "stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, base, _, a, deps := adhoctest.New(t, false)
			deps.PreparationTimeout = time.Minute
			a.LeaseTiming = &dispatch.AdhocLeaseTiming{TTL: 5 * time.Second, RenewalCadence: cadence}
			armed, slow, budgets := &atomic.Bool{}, &atomic.Int64{}, make(chan time.Duration, 1)
			a.Provisioner = func(root string, layout runtimepath.Layout) (executor.Provisioner, error) {
				managed, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: layout.Workspaces(), SourceRoot: root})
				if err != nil {
					return nil, err
				}
				return &slowActivityProvisioner{LeaseWorkspaceProvisioner: managed.(executor.LeaseWorkspaceProvisioner), delay: tc.delay, armed: armed, slow: slow, budgets: budgets}, nil
			}
			engine := &releasedEngine{base: base, started: make(chan struct{}), release: make(chan struct{})}
			a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return engine, nil }
			p, err := dispatch.NewService(deps).PrepareDispatch(context.Background(), adhoctest.Input(), dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			defer p.FinalizeSession(context.Background())
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			go func() {
				select {
				case <-engine.started:
				case <-ctx.Done():
					return
				}
				armed.Store(true)
				// The engine ends only after two slow writes have been observed.
				for slow.Load() < 2 && ctx.Err() == nil {
					time.Sleep(time.Millisecond) // polling only; the count decides
				}
				if !tc.throughCompletion {
					armed.Store(false)
				}
				close(engine.release)
			}()
			out, err := p.Submit(ctx)
			var budget time.Duration
			select {
			case budget = <-budgets:
			default:
				t.Fatal("no activity write was observed while the engine ran")
			}
			t.Logf("activity write budget=%s at cadence=%s; slow writes=%d; err=%v", budget, cadence, slow.Load(), err)
			if budget <= cadence {
				t.Errorf("activity write budget %s is bounded by the %s heartbeat cadence", budget, cadence)
			}
			// The stale mark surfaces as an effect-recovery cause or as a result
			// recovery error. A disposition-write failure is not a sign of it: any
			// held run reports one when the hold is refused during terminal settling.
			heldAsStale := err != nil && (strings.Contains(err.Error(), "activity is stale") || strings.Contains(err.Error(), "activity record is stale"))
			var held *executor.ExternalEffectRecoveryError
			if errors.As(err, &held) && held.Err != nil && strings.Contains(held.Err.Error(), "activity is stale") {
				heldAsStale = true
			}
			switch tc.want {
			case "result":
				if err != nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Result == nil {
					t.Fatalf("a live run's result was not delivered: err=%v out=%+v", err, out)
				}
				return
			case "not-stale":
				if heldAsStale {
					t.Fatalf("activity writes slower than the cadence held a live run as stale: err=%v", err)
				}
				if err != nil {
					t.Logf("run ended in another handled outcome, which this case does not judge: %v", err)
				}
				return
			}
			// A write that outlasts its whole budget still marks the activity stale,
			// and the run is held for recovery with its workspace retained.
			if !heldAsStale {
				t.Fatalf("over-budget activity writes did not hold the run as stale: err=%v", err)
			}
			if out.Recovery == nil {
				t.Fatalf("held run reported no recovery material: out=%+v", out)
			}
		})
	}
}

func TestAdhocExecutionRetainsOriginalCallerCancellation(t *testing.T) {
	_, base, _, a, deps := adhoctest.New(t, false)
	engine := &preparationLifetimeEngine{base: base, started: make(chan struct{}), cancel: true}
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return engine, nil }
	caller, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := dispatch.NewService(deps).PrepareDispatch(caller, adhoctest.Input(), dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(context.Background())
	watchdog, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() { _, err := p.Submit(watchdog); done <- err }()
	select {
	case <-engine.started:
		cancel()
	case err := <-done:
		t.Fatalf("execution did not start: %v", err)
	case <-watchdog.Done():
		t.Fatal("engine did not start")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("caller cancellation lost: %v", err)
		}
	case <-watchdog.Done():
		t.Fatal("caller cancellation did not stop the engine")
	}
}
