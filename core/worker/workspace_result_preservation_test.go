//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type resultReadinessHook struct {
	executor.WorkspaceResultReconciler
	after func(*executor.Workspace) error
}

func (p resultReadinessHook) ReconcileWorkspaceResult(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef) error {
	if err := p.WorkspaceResultReconciler.ReconcileWorkspaceResult(ctx, ws, ref); err != nil {
		return err
	}
	return p.after(ws)
}

type resultPreservationSink struct {
	executor.EventSink
	before func(executor.RunEvent)
	after  func(executor.RunEvent)
}

func (s resultPreservationSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	if s.before != nil {
		s.before(e)
	}
	receipt, err := s.EventSink.Deliver(ctx, e)
	if err == nil && s.after != nil {
		s.after(e)
	}
	return receipt, err
}
func TestWorkspaceResultLateRecordingFailureRefusesCapture(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		for _, phase := range []string{"settlement", "capture"} {
			name := phase + map[bool]string{false: "/flat", true: "/workflow"}[workflow]
			t.Run(name, func(t *testing.T) { resultPreservationRun(t, workflow, phase) })
		}
	}
}
func TestWorkspaceResultConfirmedCheckpointClearancePreservationWaitsForDrain(t *testing.T) {
	for _, workflow := range []bool{false, true} {
		t.Run(map[bool]string{false: "flat", true: "workflow"}[workflow], func(t *testing.T) { resultPreservationRun(t, workflow, "clearance") })
	}
}
func TestWorkflowResultHealthyBlockedRecorderReportsBeforeDrain(t *testing.T) {
	resultPreservationRun(t, true, "healthy")
}

type resultCloseTimer struct {
	armed   chan time.Duration
	expiry  chan time.Time
	stopped chan struct{}
	arms    atomic.Int32
}

func resultPreservationAuthority(t *testing.T, f *trustWorkspace) (*LeaseHandle, *renewalController, *initialRenewalClock, *resultCloseTimer) {
	t.Helper()
	timer := &resultCloseTimer{armed: make(chan time.Duration, 1), expiry: make(chan time.Time), stopped: make(chan struct{})}
	h, c, clock := buildResultAuthority(t, f, func(observer *leaseRenewalObserver) {
		observer.newCloseTimer = func(budget time.Duration) (<-chan time.Time, func()) {
			if timer.arms.Add(1) != 1 {
				t.Errorf("physical close timer armed again (requested %s)", budget)
				return timer.expiry, func() {}
			}
			timer.armed <- budget
			return timer.expiry, sync.OnceFunc(func() { close(timer.stopped) })
		}
	})
	return h, c, clock, timer
}

func (timer *resultCloseTimer) requireSingleArm(t *testing.T) {
	t.Helper()
	arms := timer.arms.Load()
	if arms > 1 {
		t.Fatalf("unexpected second close arm (observed %d arms)", arms)
	}
	if arms != 1 {
		t.Fatalf("physical close timer arm count = %d, want 1", arms)
	}
}

func (timer *resultCloseTimer) awaitRefusal(t *testing.T, p *leaseWorkspaceProvisioner, s *resultHeldState, done <-chan error, requireFailed bool) error {
	t.Helper()
	watchdog := time.NewTimer(resultHangWatchdog)
	defer watchdog.Stop()
	select {
	case budget := <-timer.armed:
		if budget != executor.TerminalDrainBudget {
			t.Fatalf("physical close requested %s, want %s", budget, executor.TerminalDrainBudget)
		}
	case <-s.rawEntry:
		t.Fatal("raw preservation entered while writer owned serialization")
	case err, ok := <-done:
		t.Fatalf("preservation exited before arming the physical close timer (result received=%t): %v", ok, err)
	case <-watchdog.C:
		t.Fatal("hang watchdog: physical close arm barrier")
	}

	joined := resultSubscriptionDone(p)
	if joined == nil {
		t.Fatal("physical close did not have an active subscription")
	}
	select {
	case <-s.entered:
	default:
		t.Fatal("physical close armed before the writer entered")
	}
	if requireFailed {
		select {
		case <-s.failed:
		default:
			t.Fatal("physical close armed before the late recording failure")
		}
	}
	resultRequireWriterHeld(t, s, joined)
	select {
	case <-timer.stopped:
		t.Fatal("physical close timer stopped before logical expiry")
	default:
	}
	t.Logf("physical close armed for %s, firing expiry with writer still held", executor.TerminalDrainBudget)
	close(timer.expiry)

	err := resultAwaitOutcome(t, done, s.rawEntry, "finalizer result after logical close expiry with writer still held")
	timer.requireSingleArm(t)
	resultRequireWriterHeld(t, s, joined)
	p.mu.Lock()
	closeErr := p.closeErr
	p.mu.Unlock()
	if closeErr == nil || !strings.Contains(closeErr.Error(), "workspace renewal observation drain unconfirmed") {
		t.Fatalf("logical close expiry did not cache the drain refusal: %v", closeErr)
	}
	return err
}

func resultRequireWriterHeld(t *testing.T, s *resultHeldState, joined <-chan struct{}) {
	t.Helper()
	select {
	case <-s.release:
		t.Fatal("writer released before the close refusal")
	case <-joined:
		t.Fatal("subscription joined before the close refusal")
	default:
	}
	if s.dispositions.Load() != 0 {
		t.Fatal("raw preservation entered while writer owned serialization")
	}
}

func resultAwaitOutcome(t *testing.T, done <-chan error, rawEntry <-chan struct{}, barrier string) error {
	t.Helper()
	watchdog := time.NewTimer(resultHangWatchdog)
	defer watchdog.Stop()
	select {
	case err, ok := <-done:
		if !ok {
			t.Fatalf("%s: preservation goroutine exited without a result", barrier)
		}
		return err
	case <-rawEntry:
		t.Fatal("raw preservation entered while writer owned serialization")
	case <-watchdog.C:
		t.Fatalf("hang watchdog: %s barrier", barrier)
	}
	return nil
}

func resultClosePreservationFixture(t *testing.T, p *leaseWorkspaceProvisioner, s *resultHeldState) {
	t.Helper()
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		resultCloseHeld(p, s)
	}()
	waitResultSignal(t, exited, "preservation fixture teardown")
}

func resultPreservationRun(t *testing.T, workflow bool, phase string) {
	t.Helper()
	f := newTrustWorkspace(t, true)
	s := newResultHeldState(t)
	h, c, clock, closeTimer := resultPreservationAuthority(t, f)
	f.lease.ExecutionID = h.binding.ExecutionID
	scoped, p := scopeRunWorkspace(&resultHeldProvider{f.provider, s}, h)
	defer resultClosePreservationFixture(t, p, s)
	backend := &trustBackend{}
	var ws *executor.Workspace
	ready, held := false, false
	failRecord := func() {
		if !held {
			held = true
			close(s.fail)
			waitResultSignal(t, s.failed, "late recording failure published")
		}
	}
	hook := resultReadinessHook{scoped.(executor.WorkspaceResultReconciler), func(w *executor.Workspace) error {
		ready = true
		if s.recordCalls.Load() != 2 {
			t.Error("readiness started another recorder")
		}
		select {
		case <-s.release:
			t.Error("readiness joined a released recorder")
		default:
		}
		if phase == "settlement" {
			failRecord()
		}
		if phase == "capture" {
			return os.WriteFile(filepath.Join(w.RootDir, "late-result.txt"), []byte("dirty"), 0600)
		}
		return nil
	}}
	projected := executor.PreserveWorkspaceResultReconciler(scoped, hook)
	store := &workflowCleanupStore{resumeMockCheckpointStore: newResumeMockCheckpointStore(), deleteErr: errors.New("clearance refused")}
	store.beforeDelete = func(context.Context) {
		if len(backend.results) != 1 {
			t.Error("checkpoint clearance preceded terminal confirmation")
		}
	}
	config := RunOnceConfig{Reporter: backend}
	if phase == "clearance" {
		config.Checkpoints = store
	}
	config.WrapSink = func(inner executor.EventSink) executor.EventSink {
		return resultPreservationSink{EventSink: inner, before: func(e executor.RunEvent) {
			if e.Kind == "recovery_hold" && ready && phase != "healthy" {
				failRecord()
			}
		}, after: func(e executor.RunEvent) {
			if e.Kind == "terminal_outcome" && phase == "healthy" {
				if len(backend.results) != 1 {
					t.Error("terminal receipt not confirmed")
				}
				select {
				case <-s.release:
					t.Error("healthy terminal waited for recorder release")
				default:
				}
				s.unblock()
			}
		}}
	}
	deps, err := bindRunReporting(config, h, projected, 1, "workspace_result")
	if err != nil {
		t.Fatal(err)
	}
	engine := &trustEngine{run: func(w *executor.Workspace) { ws = w; resultPark(t, c, clock, s) }}
	if workflow {
		f.lease.Workflow.ProcessYAML += "gate_bindings:\n - transition: {from: working, to: delivered}\n   gate: verification\ngates:\n verification: {}\n"
	}
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	gates := resultReconcileGates{run: func() {}}
	done := make(chan error, 1)
	exited := make(chan struct{})
	defer func() {
		s.unblock()
		waitResultSignal(t, exited, "preservation runner exit after recorder release")
	}()
	go func() {
		defer close(exited)
		defer close(done)
		ctx := executor.WithRunEventSession(h.Context(), deps.session)
		if workflow {
			r := NewWorkflowRunner(deps.source, factory, deps.provisioner, gates)
			if phase == "clearance" {
				r.SetCheckpointStore(deps.checkpoints)
			}
			done <- r.RunWorkflow(ctx, f.lease)
		} else {
			r := executor.NewRunnerRuntime(*f.lease, deps.provisioner, engine, gates, deps.source)
			if phase == "clearance" {
				r.SetCheckpointStore(deps.checkpoints)
			}
			done <- r.Run(ctx)
		}
	}()
	if phase == "healthy" {
		err = resultAwaitOutcome(t, done, nil, "healthy workflow result")
		closeTimer.requireSingleArm(t)
		select {
		case <-closeTimer.stopped:
		default:
			t.Fatal("healthy workflow returned without stopping the physical close timer")
		}
	} else {
		err = closeTimer.awaitRefusal(t, p, s, done, true)
	}
	if !ready {
		t.Fatal("healthy readiness joined optional recorder before validation")
	}
	if s.recordCalls.Load() != 2 {
		t.Fatal("late latch started a readiness replay")
	}
	if phase == "healthy" {
		if len(backend.results) != 1 || backend.results[0].WorkspaceResultRef == nil {
			t.Fatalf("healthy workflow did not deliver named Complete: %v", err)
		}
		return
	}
	if phase == "clearance" {
		if len(backend.results) != 1 || backend.results[0].WorkspaceResultRef == nil || store.deletes != 1 {
			t.Fatalf("confirmed clearance path not reached: err=%v reports=%d deletes=%d", err, len(backend.results), store.deletes)
		}
		if len(store.checkpoints) == 0 {
			t.Fatal("failed clearance lost valid checkpoint")
		}
	} else {
		var settle *executor.ExternalEffectRecoveryError
		var capture *executor.WorkspaceResultRecoveryError
		if phase == "settlement" && !errors.As(err, &settle) || phase == "capture" && !errors.As(err, &capture) {
			t.Fatalf("validation recovery lost: %v", err)
		}
		if len(backend.results) != 0 || len(backend.reasons) != 0 {
			t.Fatal("recovery submitted terminal fallback")
		}
		if phase == "settlement" {
			if got := len(backend.escalateCalls); got != 1 {
				t.Fatalf("settlement escalation count = %d, want 1", got)
			}
			if got := backend.escalateCalls[0].event.Reason; got != "EXTERNAL_EFFECT_RECOVERY_REQUIRED" {
				t.Fatalf("settlement escalation reason = %q, want EXTERNAL_EFFECT_RECOVERY_REQUIRED", got)
			}
		} else if len(backend.escalateCalls) != 0 {
			t.Fatal("recovery submitted terminal fallback")
		}
	}
	resultCheckRetained(t, ws, s)
	data, readErr := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled {
		t.Fatal("conservative durable disposition changed")
	}
	if err := p.RecordWorkspaceDisposition(h.Context(), ws, executor.WorktreeRecoveryUnsettled); err == nil {
		t.Fatal("failed preservation close was not cached")
	}
	s.unblock()
	waitResultSignal(t, resultSubscriptionDone(p), "recorder join after release")
	if err := p.RecordWorkspaceDisposition(h.Context(), ws, executor.WorktreeRecoveryUnsettled); err == nil {
		t.Fatal("late join bypassed failed preservation")
	}
	if err := p.Cleanup(h.Context(), ws); err == nil {
		t.Fatal("late join authorized cleanup")
	}
	if s.dispositions.Load() != 0 {
		t.Fatal("cached closure allowed raw provider access")
	}
}

func TestWorkspacePreservationRequiresPhysicalDrain(t *testing.T) {
	for _, entry := range []string{"notify", "hold", "inspection", "cleanup", "stop", "unreported", "finish"} {
		t.Run(entry, func(t *testing.T) {
			f := newTrustWorkspace(t, true)
			s := newResultHeldState(t)
			h, c, clock, closeTimer := resultPreservationAuthority(t, f)
			scoped, p := scopeRunWorkspace(&resultHeldProvider{f.provider, s}, h)
			defer resultClosePreservationFixture(t, p, s)
			ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
			if err != nil {
				t.Fatal(err)
			}
			resultPark(t, c, clock, s)
			join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
			if err != nil {
				t.Fatal(err)
			}
			resultAwaitReady(t, join, s)
			recovery := executor.NewWorkspaceRecoveryState(true)
			finalizer := executor.NewRunFinalizer(h.Context(), executor.RunFinalizerConfig{Lease: *f.lease, Source: &trustBackend{}, Provisioner: scoped, Recovery: recovery})
			finalizer.SetWorkspace(ws)
			done := make(chan error, 1)
			exited := make(chan struct{})
			defer func() {
				s.unblock()
				waitResultSignal(t, exited, "direct preservation exit after recorder release")
			}()
			go func() {
				defer close(exited)
				defer close(done)
				var err error
				switch entry {
				case "notify":
					err = executor.NotifyWorkspaceDisposition(h.Context(), scoped, ws, executor.WorktreeRecoveryUnsettled)
				case "hold":
					err = recovery.Hold(h.Context(), scoped, ws)
				case "inspection":
					err = recovery.PreserveInspection(h.Context(), scoped, ws)
				case "cleanup":
					_, err = recovery.PrepareCleanup(h.Context(), scoped, ws)
				case "stop":
					err = finalizer.Stop(h.Context(), &executor.WorkspaceResultRecoveryError{})
				case "unreported":
					err = finalizer.HoldUnreported(h.Context(), &executor.WorkspaceResultRecoveryError{})
				case "finish":
					err = finalizer.FinishRun(h.Context(), &executor.WorkspaceResultRecoveryError{})
				}
				done <- err
			}()
			if err := closeTimer.awaitRefusal(t, p, s, done, false); err == nil {
				t.Fatal("unjoined preservation reported success")
			}
		})
	}
}
