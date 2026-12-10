//go:build darwin || linux

package adhoclease_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runcomposition"
)

// Pause only the first accepted renewal's optional workspace observation, never
// the authority RPC. Success fixtures join it before result readiness.
type settlingRenewalBarrier struct {
	entered, release, done chan struct{}
	injectedRecorder       executor.WorkspaceRenewalRecorder
	inject, failed         chan struct{}
	once                   sync.Once
	unblock                sync.Once
	err                    error
	seedErr                error
	calls                  atomic.Int32
	positive               atomic.Int32
}
type settlingRenewalProvider struct {
	executor.LeaseWorkspaceProvisioner
	barrier *settlingRenewalBarrier
}

func (p *settlingRenewalProvider) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, at time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	provider, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, at)
	if err != nil {
		return nil, err
	}
	return &settlingRenewalProvider{provider, p.barrier}, nil
}
func (p *settlingRenewalProvider) RecordWorkspaceRenewal(ctx context.Context, ws *executor.Workspace, ref executor.LeaseRef, at time.Time) error {
	p.barrier.calls.Add(1)
	first := false
	p.barrier.once.Do(func() { first = true; close(p.barrier.entered) })
	if !first {
		return p.LeaseWorkspaceProvisioner.RecordWorkspaceRenewal(ctx, ws, ref, at)
	}
	// Ignore the observer's optional-record deadline here only to model a delayed
	// physical recorder already in flight. The channel is always released/joined.
	if p.barrier.inject != nil {
		select {
		case <-p.barrier.inject:
			expired, cancel := context.WithDeadline(ctx, time.Unix(1, 0))
			cancel()
			p.barrier.seedErr = p.barrier.injectedRecorder.RecordWorkspaceRenewal(expired, ws, ref, at)
			close(p.barrier.failed)
			<-p.barrier.release
		case <-p.barrier.release:
		}
	} else {
		<-p.barrier.release
	}
	p.barrier.err = p.LeaseWorkspaceProvisioner.RecordWorkspaceRenewal(context.WithoutCancel(ctx), ws, ref, at)
	close(p.barrier.done)
	return p.barrier.err
}

func (p *settlingRenewalProvider) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	if value == executor.WorktreeCleanupReady || value == executor.WorktreeInspectionOnly {
		p.barrier.positive.Add(1)
	}
	return p.LeaseWorkspaceProvisioner.RecordWorkspaceDisposition(ctx, ws, value)
}

type settlingTerminalBarrier struct {
	executor.EventSink
	barrier  *settlingRenewalBarrier
	terminal func() bool
}

func (s *settlingTerminalBarrier) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	if event.Kind != "terminal_outcome" {
		return s.EventSink.Deliver(ctx, event)
	}
	<-s.barrier.entered
	receipt, err := s.EventSink.Deliver(ctx, event)
	if err == nil && !s.terminal() {
		panic("terminal forwarding returned before durable confirmation")
	}
	s.barrier.unblock.Do(func() { close(s.barrier.release) })
	<-s.barrier.done
	return receipt, err
}

// ADR 0020 decision 4: a confirmed terminal wins without admitting further
// ordinary effects. A delayed renewal observation must not invent a new loss.
func TestAdhocCancellationConfirmedTerminalDelayedRenewal(t *testing.T) {
	barrier := &settlingRenewalBarrier{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var terminalEvents atomic.Int32
	var r *lifecycleRun
	r = newSemanticRun(t, func(p executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner {
		return &settlingRenewalProvider{p, barrier}
	}, func(s executor.EventSink) executor.EventSink {
		return &settlingConfirmedCancellation{EventSink: s, calls: &terminalEvents, cancel: cancel, terminal: func() bool { return terminalRows(t, r) == 1 }}
	})
	// Join the physical callback before the fixture closes its store or removes
	// paths, including a genuine preterminal authority-loss failure.
	t.Cleanup(func() {
		barrier.unblock.Do(func() { close(barrier.release) })
		select {
		case <-barrier.entered:
			<-barrier.done
		default:
		}
	})
	r.e.beforeComplete = func() {
		<-barrier.entered
		barrier.unblock.Do(func() { close(barrier.release) })
		<-barrier.done
	}
	result := r.start(ctx)
	ws := lifecycleReady(t, r)
	close(r.e.release)
	got := lifecycleJoined(t, r, result)
	if barrier.err != nil || got.err != nil || !got.o.Terminal.Confirmed || got.o.Terminal.Kind != executor.TerminalReportComplete || terminalRows(t, r) != 1 {
		t.Fatalf("settled terminal contaminated by delayed renewal: recorder=%v err=%v receipt=%+v reports=%d", barrier.err, got.err, got.o.Terminal, terminalRows(t, r))
	}
	if ctx.Err() != context.Canceled {
		t.Fatal("prepared terminal cancellation not exercised")
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("confirmed drain did not clean per-lease workspace: %v", err)
	}
	assertNoSecondInvocationOutcome(t, result)
	assertSingleTerminalEvent(t, got, terminalEvents.Load(), 1)
}

// This witness cancels after durable confirmation, independently of recorder readiness.
type settlingConfirmedCancellation struct {
	executor.EventSink
	calls    *atomic.Int32
	cancel   context.CancelFunc
	terminal func() bool
}

func (s *settlingConfirmedCancellation) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	receipt, err := s.EventSink.Deliver(ctx, event)
	if event.Kind == "terminal_outcome" {
		s.calls.Add(1)
		if err == nil && !s.terminal() {
			panic("terminal receipt not durable")
		}
		s.cancel()
	}
	return receipt, err
}
func TestAdhocResultReadinessRetainsTerminalDependentRecorder(t *testing.T) {
	barrier := &settlingRenewalBarrier{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	barrier.inject, barrier.failed = make(chan struct{}), make(chan struct{})
	var provider executor.LeaseWorkspaceProvisioner
	var r *lifecycleRun
	r = newSemanticRun(t, func(p executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner {
		provider = &settlingRenewalProvider{p, barrier}
		return provider
	}, func(s executor.EventSink) executor.EventSink {
		return &settlingTerminalBarrier{EventSink: s, barrier: barrier, terminal: func() bool { return terminalRows(t, r) == 1 }}
	})
	// The host guard can reject an expired budget before entering the managed
	// recorder. Inject at that managed boundary inside the existing serial call.
	raw, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: r.g.SourceRoot, BaseDir: r.f.config.Layout.Workspaces()})
	if err != nil {
		t.Fatal(err)
	}
	barrier.injectedRecorder = raw.(executor.WorkspaceRenewalRecorder)
	// Inject after engine observation and gate input capture through the existing
	// checkpoint hook, while the accepted recorder callback remains unjoined.
	reporter := r.f.store.NewReporter(r.g, nil)
	factory := worker.EngineFactory(func(string) (executor.RuntimeEngine, error) { return r.e, nil })
	caps := runcomposition.NewCapabilities(nil)
	checkpoints := settlingFailureCheckpoint{run: func(cp executor.GateCheckpoint) {
		close(barrier.inject)
		<-barrier.failed
		if !errors.Is(barrier.seedErr, context.DeadlineExceeded) || !executor.WorktreeRecordActivityStale(cp.WorkspacePath) {
			t.Error("managed recording failure did not latch", barrier.seedErr)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(cp.WorkspacePath), "activity-stale.json")); err != nil {
			t.Error("activity marker not published", err)
		}
	}}
	r.runner = worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: reporter, Provisioner: provider, EngineFactory: factory, Gates: caps.GateRunner(), Workflow: caps.Workflow(reporter, factory, provider), Checkpoints: checkpoints, WrapSink: func(inner executor.EventSink) executor.EventSink {
		return &settlingTerminalBarrier{EventSink: inner, barrier: barrier, terminal: func() bool { return terminalRows(t, r) == 1 }}
	}})
	defer func() { barrier.unblock.Do(func() { close(barrier.release) }); <-barrier.done }()
	r.e.beforeComplete = func() { <-barrier.entered }
	result := r.start(t.Context())
	ws := lifecycleReady(t, r)
	close(r.e.release)
	got := lifecycleJoined(t, r, result)
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(got.err, &recovery) || got.o.Terminal.Attempted || terminalRows(t, r) != 0 {
		t.Fatalf("unjoined writer must refuse before terminal: err=%v receipt=%+v rows=%d", got.err, got.o.Terminal, terminalRows(t, r))
	}
	if barrier.positive.Load() != 0 || barrier.calls.Load() != 1 {
		t.Fatal("unjoined writer admitted positive disposition or another recorder")
	}
	if !executor.WorktreeRecordActivityStale(ws.RootDir) {
		t.Fatal("unjoined writer has no observation hold")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal(err)
	}
	barrier.unblock.Do(func() { close(barrier.release) })
	<-barrier.done
	if terminalRows(t, r) != 0 {
		t.Fatal("late join reported terminal")
	}
	if _, err := os.Stat(ws.RootDir); err != nil {
		t.Fatal("late join removed recovery tree", err)
	}
	assertNoSecondInvocationOutcome(t, result)
}

func TestAdhocHealthyTerminalDependentRecorderAdmitsResult(t *testing.T) {
	barrier := &settlingRenewalBarrier{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	var r *lifecycleRun
	r = newSemanticRun(t, func(p executor.LeaseWorkspaceProvisioner) executor.LeaseWorkspaceProvisioner {
		return &settlingRenewalProvider{p, barrier}
	}, func(s executor.EventSink) executor.EventSink {
		return &settlingTerminalBarrier{EventSink: s, barrier: barrier, terminal: func() bool { return terminalRows(t, r) == 1 }}
	})
	defer func() { barrier.unblock.Do(func() { close(barrier.release) }); <-barrier.done }()
	r.e.beforeComplete = func() { <-barrier.entered }
	result := r.start(t.Context())
	ws := lifecycleReady(t, r)
	close(r.e.release)
	got := lifecycleJoined(t, r, result)
	if !got.o.Terminal.Confirmed || got.o.Terminal.Kind != executor.TerminalReportComplete || terminalRows(t, r) != 1 {
		t.Fatalf("healthy optional recorder prevented terminal admission: err=%v receipt=%+v", got.err, got.o.Terminal)
	}
	if barrier.calls.Load() != 1 {
		t.Fatal("healthy cutoff admitted another recorder")
	}
	// A post-terminal ordinary guard can refuse observation; that retains material
	// without retracting the confirmed outcome or inventing a second terminal.
	if barrier.positive.Load() == 0 {
		if _, err := os.Stat(ws.RootDir); err != nil {
			t.Fatal("unconfirmed drain removed material", err)
		}
	}
	assertNoSecondInvocationOutcome(t, result)
}

// A passed-gate save is after observation and before result readiness.
type settlingFailureCheckpoint struct{ run func(executor.GateCheckpoint) }

func (s settlingFailureCheckpoint) SaveCheckpoint(_ context.Context, cp executor.GateCheckpoint) error {
	s.run(cp)
	return nil
}
func (settlingFailureCheckpoint) LoadCheckpoint(context.Context, string) (*executor.GateCheckpoint, error) {
	return nil, nil
}
func (settlingFailureCheckpoint) ListCheckpoints(context.Context) ([]executor.GateCheckpoint, error) {
	return nil, nil
}
func (settlingFailureCheckpoint) DeleteCheckpoint(context.Context, string) error { return nil }
