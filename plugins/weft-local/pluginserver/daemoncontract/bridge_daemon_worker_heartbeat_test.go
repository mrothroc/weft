package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// These tests pin the two properties that make the liveness pulse usable as an
// "is anything draining this project?" oracle: it must advance while a task is
// IN FLIGHT (so a worker busy on a long run is never misread as absent), and its
// ticker must stop when the worker does (so a shut-down worker stops looking
// alive, and the goroutine does not outlive Run).
//
// The wiring is real where it matters: a REAL core/worker.WorkerLoop driving the
// REAL plugin worker backend over the stdio transport, with the real sqlite
// store underneath. core/worker is not edited; the one seam a test needs — the
// heartbeat interval — is not configurable in the plugin (30s) and is therefore
// rewritten by a small DECORATOR around the lifecycle. That is honest because
// the ticker lives in core and the pulse write lives in the plugin: the
// decorator changes only how often the real ticker fires, so what is measured is
// core's independence from task execution plus the plugin's write on each beat.
//
// It does NOT measure core/worker's own hbWg accounting (that is core's unit
// test); it measures the observable contract the host depends on.

// heartbeatLifecycleDecorator forwards registrations and heartbeats to the real
// plugin backend and rewrites ONLY the returned heartbeat interval, so the real
// ticker can be observed at test speed. Heartbeats are real plugin heartbeat
// calls — that write is the behaviour under test.
type heartbeatLifecycleDecorator struct {
	client *servertest.StdioClient
	tick   time.Duration
	// beats is touched by the loop's heartbeat goroutine (Add) and read by the
	// test goroutine (Load), so it must be atomic: a plain int is a data race
	// under -race.
	beats atomic.Int64
}

func (d *heartbeatLifecycleDecorator) Register(_ context.Context, identity coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	resp := d.client.Call("worker_register", daemonproto.WorkerRegisterParams{Identity: identity})
	if resp.Error != nil {
		return coreworker.RegisterResponse{}, resp.Error
	}
	var out coreworker.RegisterResponse
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return coreworker.RegisterResponse{}, err
	}
	// The plugin's interval is a package const with no configuration seam; the
	// ticker that consumes it is core's. Rewriting the response here is the only
	// way to observe the real ticker at test speed without editing core/worker.
	out.HeartbeatInterval = d.tick
	return out, nil
}

func (d *heartbeatLifecycleDecorator) Heartbeat(_ context.Context) (coreworker.HeartbeatResponse, error) {
	resp := d.client.Call("worker_heartbeat", nil)
	if resp.Error != nil {
		return coreworker.HeartbeatResponse{}, resp.Error
	}
	d.beats.Add(1)
	var out coreworker.HeartbeatResponse
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return coreworker.HeartbeatResponse{}, err
	}
	return out, nil
}

// Close forwards to the real plugin deregister, exactly as the real backend
// does. It used to be a no-op stub (nothing was sent on shutdown), which was an
// accident of how this decorator was first assembled rather than a modelled
// behaviour: core/worker calls Close at "drain complete" and the production
// backend now clears the liveness pulse there, so leaving the decorator inert
// would have this test assert the OPPOSITE of production — that the pulse
// survives a clean shutdown.
func (d *heartbeatLifecycleDecorator) Close() error {
	resp := d.client.Call("worker_deregister", nil)
	if resp.Error != nil {
		return resp.Error
	}
	return nil
}

// TestWorkerHeartbeat_AdvancesWhileTaskInFlightAndStopsOnShutdown is the D3
// integration test: with a REAL WorkerLoop blocked inside a task, the per-project
// pulse must advance at least twice; after shutdown (Run returns), it must stop
// advancing. A pulse that only advanced between tasks would fail the first half;
// a ticker that outlived the loop would fail the second.
func TestWorkerHeartbeat_AdvancesWhileTaskInFlightAndStopsOnShutdown(t *testing.T) {
	h, _, lease := newWorkflowStateRun(t)
	// Preserve the unrooted acquisition identity and the unscoped queue row.

	const tick = 50 * time.Millisecond
	decorator := &heartbeatLifecycleDecorator{client: &h.StdioClient, tick: tick}
	engine := &drainingHeartbeatEngine{started: make(chan struct{}, 1), release: make(chan struct{})}

	// The lease is handed to the loop already acked by newWorkflowStateRun, and
	// the leaser adapter returns it once so the loop enters Execute immediately
	// rather than polling.
	leaser := &workflowStateLeaser{h: h, first: lease}
	loop := coreworker.NewWorkerLoop(
		leaser,
		&workflowStateSource{h: h},
		decorator,
		func(string) (executor.RuntimeEngine, error) { return engine, nil },
		progressTestWorkspace{h.Root},
		progressTestGates{},
		coreworker.WorkerIdentity{
			// MUST match the identity the harness's acked lease is claimed under
			// (servertest.WorkerID): the plugin's progress/state reporting checks the
			// lease owner, so a different id is refused before Execute is reached.
			WorkerID:    servertest.WorkerID,
			Engines:     servertest.WorkerIdentity().Engines,
			MaxParallel: 1,
			Version:     "1.0",
		},
		1,
		tick,
		tick,
	)

	before := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()

	// The engine must actually be running: if the loop were idle, "the pulse
	// advanced" would be vacuous. This makes the in-flight claim real.
	select {
	case <-engine.started:
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		t.Fatal("the loop never entered Execute; the in-flight claim is unproven")
	}

	// Count DISTINCT pulses observed WHILE the task is still in flight. Reading
	// through the store (not the transport) keeps the single-threaded test client
	// exclusively owned by the Run goroutine: this goroutine never calls h.call.
	//
	// THREE, not two: the register handler already wrote one pulse before the
	// engine started, so two distinct values can be that register pulse plus a
	// single heartbeat. Three distinct values observed from here — where the first
	// sample may still be the register pulse — requires at least TWO
	// heartbeat-driven advances, which is the property under test.
	seen := map[time.Time]bool{}
	deadline := time.Now().Add(10 * time.Second)
	for len(seen) < 3 && time.Now().Before(deadline) {
		if rec, err := h.Store.ReadWorkerLiveness(context.Background(), h.Root); err == nil {
			seen[rec.LastSeen] = true
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(seen) < 3 {
		cancel()
		<-done
		t.Fatalf("worker_liveness advanced %d time(s) while the task was in flight (heartbeats=%d); want >= 3 distinct pulses from here (>= 2 heartbeat-driven advances) — the ticker must be independent of task execution", len(seen), decorator.beats.Load())
	}
	if beats := decorator.beats.Load(); beats < 2 {
		t.Errorf("only %d heartbeat(s) while >= 3 distinct pulses were observed; the register pulse cannot account for an in-flight advance", beats)
	}
	t.Logf("pulse advanced %d times while the task was in flight (heartbeats=%d)", len(seen), decorator.beats.Load())

	// SHUTDOWN begins, but the task is still blocked, so the worker is in its
	// DRAIN window: the poll loop has exited on cancel while the in-flight task
	// finishes. core/worker documents that the heartbeat goroutine survives this
	// window (it runs on its own context precisely so liveness is not lost while
	// tasks drain) — and that is a property the guard depends on, because a
	// redispatch issued during a graceful shutdown must not see the consumer as
	// absent. Assert at least one further heartbeat here, then release the engine.
	beatsBeforeCancel := decorator.beats.Load()
	cancel()
	drainDeadline := time.Now().Add(2 * time.Second)
	for decorator.beats.Load() <= beatsBeforeCancel && time.Now().Before(drainDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	// Still in flight: the drain cannot have completed, because this goroutine has
	// not released the engine yet.
	select {
	case <-engine.release:
		t.Fatal("instrument: the engine was released, so this is not the drain window")
	default:
	}
	if decorator.beats.Load() <= beatsBeforeCancel {
		t.Errorf("no heartbeat during the shutdown drain; a redispatch racing a graceful stop would read the consumer as absent")
	}

	close(engine.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error after cancel: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return after the engine was released")
	}
	beatsAtShutdown := decorator.beats.Load()

	// The pulse must be CLEARED by the clean shutdown that Close sends, and must
	// not re-appear: the ticker goroutine must not outlive Run, and
	// worker_deregister must be the last word on this project's liveness. This
	// replaces the pre-deregister assertion ("the pulse froze rather than
	// advanced"), which is now strictly weaker than the truth: a frozen pulse
	// would still count as a live consumer for up to 10m.
	rec, err := h.Store.ReadWorkerLiveness(context.Background(), h.Root)
	if !errors.Is(err, sqlite.ErrWorkerLivenessNotFound) {
		t.Fatalf("read pulse after shutdown = (%+v, %v); want ErrWorkerLivenessNotFound — a clean shutdown must deregister the pulse so the consumer reads as gone immediately", rec, err)
	}
	// Wait five tick intervals and re-read: neither a straggler heartbeat nor a
	// residual row may resurrect the pulse after Run returned.
	time.Sleep(5 * tick)
	if rec, err := h.Store.ReadWorkerLiveness(context.Background(), h.Root); !errors.Is(err, sqlite.ErrWorkerLivenessNotFound) {
		t.Errorf("pulse re-appeared after shutdown: (%+v, %v); want ErrWorkerLivenessNotFound", rec, err)
	}
	if decorator.beats.Load() != beatsAtShutdown {
		t.Errorf("heartbeat calls continued after Run returned: %d -> %d", beatsAtShutdown, decorator.beats.Load())
	}

	// Goroutine accounting. The repo has NO goleak-style harness (no
	// runtime.NumGoroutine or goleak use anywhere in the tree), so this is a
	// deliberately WEAK instrument: a bounded settle and a tolerance, because
	// transport/sqlite internals may retire asynchronously. The STRONG evidence
	// that nothing outlived the loop is above — Run returned and the pulse froze,
	// which is the wait-for-ticker contract made observable.
	settleDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(settleDeadline) && runtime.NumGoroutine() > before+2 {
		time.Sleep(20 * time.Millisecond)
	}
	afterCount := runtime.NumGoroutine()
	if afterCount > before+2 {
		t.Errorf("goroutines after shutdown = %d, more than the pre-run %d + 2 tolerance (weak instrument: a leak would also have kept beating/frozen nothing, both asserted above)", afterCount, before)
	}
	t.Logf("goroutines: before=%d after=%d (weak instrument, see comment)", before, afterCount)
}

// Keep the cancellation drain observable while honoring immediate cancellation.
type drainingHeartbeatEngine struct {
	started chan struct{}
	release chan struct{}
}

func (e *drainingHeartbeatEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.started <- struct{}{}
	<-ctx.Done()
	<-e.release
	return gate.StageOutput{}, ctx.Err()
}
