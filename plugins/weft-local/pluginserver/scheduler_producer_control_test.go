//go:build unix

package pluginserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// The parent supplies a private journal and reservation. This helper owns only
// that lock and is never an installed daemon or registered worker.
func TestSchedulerProducer_SubmissionGuardHelper(t *testing.T) {
	path := os.Getenv("WEFT_SCHEDULER_GUARD_TEST_JOURNAL")
	if path == "" {
		return
	}
	unlock, err := admissionstore.New(path).LockSchedulerSubmission(t.Context(), os.Getenv("WEFT_SCHEDULER_GUARD_TEST_RESERVATION"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unlock(); err != nil {
			t.Errorf("release helper guard: %v", err)
		}
	}()
	if _, err = fmt.Fprintln(os.Stdout, "GUARD_READY"); err != nil {
		t.Fatal(err)
	}
	<-time.After(time.Minute)
	t.Fatal("parent did not stop its helper")
}

func TestSchedulerProducer_SubmissionGuardHostCrash(t *testing.T) {
	f := newRedispatchFixture(t)
	h := newSchedulerHostFixture(t, f)
	contract, err := h.backend(t).SchedulerDispatchContract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	request := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: "owned-crash-reservation", ProviderNamespace: contract.ProviderNamespace, RepoRoot: h.root, ProducerID: "owned-crash-producer", Window: daemonproto.FrontierWindow{IDs: []string{f.releaseID}}}
	request.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	slot, _, err := h.deps.AdmissionJournal.ReserveSchedulerCapacity(t.Context(), request, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.deps.AdmissionJournal.MarkSchedulerLeaseIntent(t.Context(), slot); err != nil {
		t.Fatal(err)
	}
	// The actual kernel guard is held in another process, not a fabricated busy reply.
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// #nosec G702 -- re-exec this go-test-built binary with fixed argv; no shell or caller-selected executable.
	cmd := exec.Command(binary, "-test.run=^TestSchedulerProducer_SubmissionGuardHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "WEFT_SCHEDULER_GUARD_TEST_JOURNAL="+h.root+"/.weft/daemon.db", "WEFT_SCHEDULER_GUARD_TEST_RESERVATION="+request.ReservationID)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	log := &concurrencyLog{}
	cmd.Stderr = log
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	joined := false
	defer func() {
		if !joined {
			_ = cmd.Process.Kill()
			<-waited
		}
	}()
	ready := make(chan string, 1)
	go func() {
		scan := bufio.NewScanner(stdout)
		if scan.Scan() {
			ready <- scan.Text()
		} else {
			ready <- ""
		}
	}()
	select {
	case line := <-ready:
		if line != "GUARD_READY" {
			t.Fatalf("helper readiness=%q %s", line, log.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("helper readiness timeout %s", log.String())
	}
	cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
	_, err = dispatch.NewService(cold.deps).ReconcileScheduler(t.Context(), cold.backend(t), contract)
	var busy *dispatch.SchedulerPreparationInProgressError
	if !errors.As(err, &busy) || busy.ReservationID != request.ReservationID {
		t.Fatalf("live process guard not preserved: %v", err)
	}
	before, err := cold.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), request.ReservationID)
	if err != nil || before.RetiredAt != nil {
		t.Fatalf("live R retired: %+v %v", before, err)
	}
	if err = cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-waited:
		joined = true
	case <-time.After(10 * time.Second):
		t.Fatal("owned guard helper not joined")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("unexpected helper exit: %v", err)
	}
	task := f.createTask(t, "slot becomes reusable after owner death")
	if err = cold.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	old, err := cold.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), request.ReservationID)
	if err != nil || old.RetiredAt == nil {
		t.Fatalf("dead guard prevented first-pass retirement: %+v %v", old, err)
	}
	if n, err := cold.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); err != nil || n != 1 {
		t.Fatalf("quota not reused: %d %v", n, err)
	}
	var queued int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending'", task).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("first-pass new admission=%d %v", queued, err)
	}
	canary := f.createTask(t, "delayed old reservation cannot claim")
	delayed, err := cold.backend(t).AcquireSchedulerLease(t.Context(), request)
	if err != nil || delayed.State != "sealed_no_grant" || delayed.Grant != nil {
		t.Fatalf("delayed owner claimed: %+v %v", delayed, err)
	}
	f.assertLifecycle(t, canary, "todo", "")
	t.Logf("OWNED_GUARD_CRASH pid=%d readiness=lock SIGKILL=confirmed Wait=joined first_pass=sealed quota=reused", cmd.Process.Pid)
}

func TestSchedulerProducer_StopUncertainSubmission(t *testing.T) {
	for _, phase := range []string{"transfer", "submission", "accepted_reply"} {
		t.Run(phase, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "stop while provider delivery is uncertain")
			h := newSchedulerHostFixture(t, f)
			target := "enqueue"
			if phase == "transfer" {
				target = daemonproto.MethodSchedulerDispatchTransfer
			}
			entered := make(chan struct{})
			var once sync.Once
			var disconnected atomic.Bool
			h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if disconnected.Load() {
					return nil, errors.New("private transport disconnected")
				}
				if method == target && (method != daemonproto.MethodSchedulerDispatchTransfer || schedulerOwnershipTransfer(t, method, raw)) {
					if phase == "accepted_reply" {
						if _, err := h.registry.HandleRequest(ctx, "stop-uncertain", "daemon", method, raw); err != nil {
							return nil, err
						}
					}
					once.Do(func() { close(entered) })
					<-ctx.Done()
					disconnected.Store(true)
					return nil, ctx.Err()
				}
				result, err := h.registry.HandleRequest(ctx, "stop-uncertain", "daemon", method, raw)
				return result, schedulerResponseEvidence(err)
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			p, err := daemon.NewProducer(daemon.Config{MaxConcurrent: 1, DispatchInterval: time.Hour, DrainTimeout: 100 * time.Millisecond}, daemon.ProducerDeps{Service: dispatch.NewService(h.deps), Backend: h.backend(t), Scope: weftlocal.NewSDLCScopeProvider(f.store)})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			joined := make(chan struct{})
			go func() { defer close(joined); done <- p.Run(ctx) }()
			t.Cleanup(func() { cancel(); schedulerWait(t, joined, "uncertain submission joined") })
			schedulerWait(t, entered, "provider call in flight")
			before, err := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
			if err != nil || len(before) != 1 || before[0].RunID == "" || before[0].Key == "" {
				t.Fatalf("missing uncertain identity: %+v %v", before, err)
			}
			cancel()
			schedulerWait(t, joined, "shutdown joined unknown delivery")
			if err = <-done; err != nil {
				t.Fatal(err)
			}
			after, err := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
			if err != nil || len(after) != 1 || after[0].Request.ReservationID != before[0].Request.ReservationID || after[0].RunID != before[0].RunID || after[0].Key != before[0].Key {
				t.Fatalf("stop lost uncertainty identity/count: before=%+v after=%+v %v", before, after, err)
			}
			if schedulerSubmissionGoroutines() != 0 {
				t.Fatal("uncertain submission leaked task")
			}
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if err = cold.producer(t).Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			var queued int
			var run string
			if err = f.store.DB().QueryRow("SELECT count(*),MIN(run_id) FROM task_queue WHERE task_id=?", task).Scan(&queued, &run); err != nil || queued != 1 || run != before[0].RunID {
				t.Fatalf("recovery rotated/duplicated accepted run: %d %s %v", queued, run, err)
			}
		})
	}
}

func TestSchedulerProducer_ShutdownCeilingDuringReconcile(t *testing.T) {
	f := newRedispatchFixture(t)
	f.createTask(t, "shutdown owns both preparation and reconciliation")
	h := newSchedulerHostFixture(t, f)
	parked := schedulerParkHydration(h)
	// A slow host: preparation unwinds for 150ms after stop, longer than the
	// 100ms drain ceiling. The ceiling is an owned timer fired only after the
	// detached cleanup has begun, so wall-clock speed cannot decide this test.
	stall := make(chan struct{})
	parked.cancelled = make(chan struct{})
	go func() { <-parked.cancelled; time.Sleep(150 * time.Millisecond); close(stall) }()
	parked.finishCancel = stall
	drain := newFixtureTimer(t, "dispatch-shutdown-drain", 100*time.Millisecond)
	clock := newSchedulerControllerClock()
	reconcileEntered, reconcileCancelled, allowReconcile := make(chan struct{}), make(chan struct{}), make(chan struct{})
	cleanupEntered, cleanupFinished := make(chan struct{}), make(chan struct{})
	var releaseReconcile, enterCleanup, finishCleanup sync.Once
	var discoveries atomic.Int32
	h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodSchedulerDispatchReconcile && discoveries.Add(1) == 2 {
			close(reconcileEntered)
			<-ctx.Done()
			close(reconcileCancelled)
			// Cancellation has reached this call. Its cooperative exit is joined only
			// after the test releases the finite drain barrier; it cannot own A's ceiling.
			<-allowReconcile
			return nil, ctx.Err()
		}
		if method == daemonproto.MethodWorkSessionRelease {
			enterCleanup.Do(func() { close(cleanupEntered) })
			<-ctx.Done()
			finishCleanup.Do(func() { close(cleanupFinished) })
			return nil, ctx.Err()
		}
		result, err := h.registry.HandleRequest(ctx, "stop-during-reconcile", "daemon", method, raw)
		return result, schedulerResponseEvidence(err)
	}, func() []string { return []string{"engine"} })
	h.deps.Enqueuer = h.queue
	p, err := daemon.NewProducer(daemon.Config{MaxConcurrent: 1, DispatchInterval: time.Second, DrainTimeout: 100 * time.Millisecond}, daemon.ProducerDeps{Service: dispatch.NewService(h.deps), Backend: h.backend(t), Scope: weftlocal.NewSDLCScopeProvider(f.store), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(drain.attach(t.Context(), "dispatch-preparation", "dispatch-reconcile", "dispatch-detached-cleanup"))
	joined := make(chan struct{})
	var runErr error
	go func() { defer close(joined); runErr = p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		releaseReconcile.Do(func() { close(allowReconcile) })
		schedulerWait(t, joined, "shutdown joins reconciliation and preparation")
	})
	schedulerWait(t, parked.entered, "preparation in flight before shutdown")
	schedulerWait(t, clock.resets, "controller interval armed")
	if !clock.advance(clock.Now().Add(time.Second)) {
		t.Fatal("interval did not fire")
	}
	schedulerWait(t, reconcileEntered, "controller reconciliation in flight")
	cancel()
	schedulerWait(t, reconcileCancelled, "reconciliation observes parent stop")
	schedulerWait(t, cleanupEntered, "preparation detached cleanup begins")
	if !drain.fire() {
		t.Fatal("drain ceiling was not armed by shutdown")
	}
	select {
	case <-cleanupFinished:
	case <-time.After(2 * time.Second):
		t.Error("preparation cleanup ceiling waited for the controller's reconciliation join")
	}
	select {
	case <-joined:
		t.Error("Run returned before its reconciliation callback joined")
	default:
	}
	releaseReconcile.Do(func() { close(allowReconcile) })
	schedulerWait(t, joined, "both owned operations joined")
	if runErr != nil {
		t.Fatal(runErr)
	}
	if schedulerSubmissionGoroutines() != 0 {
		t.Fatal("shutdown leaked owned submission")
	}
	if count, err := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); err != nil || count != 1 {
		t.Fatalf("unconfirmed cleanup falsely retired capacity: %d %v", count, err)
	}
}
