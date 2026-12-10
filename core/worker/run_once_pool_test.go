//go:build unix

package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestRunOnceSharedResumeAdmission(t *testing.T) {
	t.Run("saved_grant", func(t *testing.T) {
		authority := &ackWindowRenewer{}
		loop := NewWorkerLoop(authority, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
		loop.runs.cadence = time.Second
		lease := &executor.TaskLease{Run: fixtureRun("saved-grant", "epoch"), LeaseToken: "saved-grant", LeaseGeneration: "epoch"}
		_, h, err := loop.captureExecution(t.Context(), lease, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer loop.retireExecution(h)
		if err := loop.startLeaseRenewal(h, 0, true); err != nil {
			t.Fatalf("shared bootstrap lost saved-grant resume flag: %v", err)
		}
		h.mu.Lock()
		c := h.renewal
		h.mu.Unlock()
		c.mu.Lock()
		ceiling := c.ceiling
		c.mu.Unlock()
		if authority.calls.Load() != 1 || ceiling != MaxResumeRenewalHeartbeatIntervals*time.Second {
			t.Fatalf("saved grant did not use resume ceiling: calls=%d ceiling=%v", authority.calls.Load(), ceiling)
		}
	})
	t.Run("fresh_invocation", func(t *testing.T) {
		authority := &ackWindowRenewer{}
		var engines atomic.Int32
		runner := NewRunOnceExecutor(RunOnceConfig{Reporter: &wfMockBackend{}, Provisioner: &wfMockProvisioner{rootDir: t.TempDir()}, EngineFactory: func(string) (executor.RuntimeEngine, error) {
			engines.Add(1)
			return &wfMockEngine{}, nil
		}})
		lease := executor.TaskLease{Run: fixtureRun("fresh-grant", "epoch"), LeaseToken: "fresh-grant", LeaseGeneration: "epoch"}
		_, err := runner.RunOnce(t.Context(), RunInput{Lease: lease, Authority: authority, ResultExpectation: "observational", RenewalCadence: time.Second, NextSequence: 1})
		if !errors.Is(err, executor.ErrLeaseLost) || authority.calls.Load() != 0 || engines.Load() != 0 {
			t.Fatalf("fresh invocation accepted resume admission without TTL: err=%v renewals=%d engines=%d", err, authority.calls.Load(), engines.Load())
		}
	})
}

type poolCleanupJoinBackend struct {
	poolEffectBackend
	entered     chan struct{}
	release     chan struct{}
	closed      chan struct{}
	exited      atomic.Bool
	closedEarly atomic.Bool
}

func (b *poolCleanupJoinBackend) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != loss.Lease || binding.ExecutionID != loss.ExecutionID || binding.TaskID != loss.TaskID {
		return errors.New("loss cleanup lost normalized authenticated binding")
	}
	close(b.entered)
	<-b.release
	b.exited.Store(true)
	return nil
}
func (b *poolCleanupJoinBackend) Close() error {
	b.closedEarly.Store(!b.exited.Load())
	close(b.closed)
	return nil
}

func TestWorkerLoopRunJoinsSharedLossCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := &poolCleanupJoinBackend{poolEffectBackend: poolEffectBackend{polled: make(chan struct{})}, entered: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{})}
	loop := NewWorkerLoop(b, b, b, nil, nil, nil, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	lease := &executor.TaskLease{Run: fixtureRun("cleanup-grant", "epoch"), TaskID: "cleanup-task", LeaseToken: "cleanup-grant", LeaseGeneration: "epoch"}
	_, h, err := loop.captureExecution(ctx, lease, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer loop.retireExecution(h)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-b.polled:
	case <-time.After(time.Second):
		t.Fatal("pool did not start")
	}
	h.Lose(executor.LeaseLossOwnerMismatch, errors.New("revoked grant"))
	select {
	case <-b.entered:
	case <-time.After(time.Second):
		t.Fatal("shared cleanup did not start")
	}
	cancel()
	select {
	case <-b.closed:
		close(b.release)
		<-done
		t.Fatal("WorkerLoop closed lifecycle before shared loss cleanup exited")
	case <-time.After(100 * time.Millisecond):
	}
	close(b.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("pool did not join released cleanup")
	}
	if !b.exited.Load() || b.closedEarly.Load() {
		t.Fatal("lifecycle close bypassed shared cleanup join")
	}
}

type poolTerminalWitness struct {
	executor.EventSink
	terminalError error
}

func (s *poolTerminalWitness) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	receipt, err := s.EventSink.Deliver(ctx, event)
	if event.Kind == "terminal_outcome" {
		s.terminalError = err
	}
	return receipt, err
}

func TestRunOncePoolUnavailableTerminalParity(t *testing.T) {
	f := newTrustWorkspace(t, false)
	f.lease.LeaseTimeout = 5 * time.Minute
	f.lease.Workflow.ProcessYAML = poolEffectWorkflow + "   allow_unresolved: fixture evaluator absent\n"
	b := &poolEffectBackend{}
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return nil, &gate.EvaluationError{Reason: "provider_unavailable", Class: gate.UnavailabilityUnresolved}
	}}
	var witness *poolTerminalWitness
	r := NewRunOnceExecutor(RunOnceConfig{Reporter: b, Provisioner: f.provider, EngineFactory: func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, Gates: gates, WrapSink: func(s executor.EventSink) executor.EventSink {
		witness = &poolTerminalWitness{EventSink: s}
		return witness
	}})
	_, err := r.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: b, RenewalCadence: 30 * time.Second, NextSequence: 1})
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || stringsCount(b.trace.snapshot(), "escalate") != 1 {
		if witness != nil && witness.terminalError != nil && witness.terminalError.Error() == "terminal task specification differs from prepared outcome" {
			t.Fatal("legacy terminal projection changed nil task specification to JSON null and violated frozen delivery capability")
		}
		t.Fatal("single sink changed default-unavailable escalation behavior")
	}
}

type poolHeartbeatDriverBackend struct {
	poolEffectBackend
	finished     chan struct{}
	extraRenewal chan struct{}
	calls        atomic.Int32
}

func (*poolHeartbeatDriverBackend) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	return RegisterResponse{Accepted: true, HeartbeatInterval: time.Millisecond}, nil
}
func (b *poolHeartbeatDriverBackend) Heartbeat(ctx context.Context) (HeartbeatResponse, error) {
	select {
	case <-b.finished:
		return HeartbeatResponse{OK: true}, nil
	case <-ctx.Done():
		return HeartbeatResponse{}, ctx.Err()
	}
}
func (b *poolHeartbeatDriverBackend) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	if b.calls.Add(1) > 1 {
		select {
		case b.extraRenewal <- struct{}{}:
		default:
		}
		return LeaseRenewal{}, errors.New("renewal before heartbeat acknowledgment")
	}
	return b.poolEffectBackend.RenewLease(ctx, ref)
}
func (b *poolHeartbeatDriverBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	if err := b.poolEffectBackend.Complete(ctx, token, result); err != nil {
		return err
	}
	close(b.finished)
	return nil
}

func TestWorkerLoopPoolRenewalUsesHeartbeatDriver(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lease := &executor.TaskLease{Run: fixtureRun("pool-driver-bearer", "epoch"), TaskID: "pool-driver-task", LeaseToken: "pool-driver-bearer", LeaseGeneration: "epoch", LeaseTimeout: 5 * time.Minute, Contract: executor.TaskContract{GateNames: []string{"inspect"}}}
	b := &poolHeartbeatDriverBackend{poolEffectBackend: poolEffectBackend{lease: lease, polled: make(chan struct{})}, finished: make(chan struct{}), extraRenewal: make(chan struct{}, 1)}
	entered, release := make(chan struct{}), make(chan struct{})
	engine := workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		close(entered)
		select {
		case <-release:
			return gate.StageOutput{}, nil
		case <-ctx.Done():
			return gate.StageOutput{}, ctx.Err()
		}
	})
	loop := NewWorkerLoop(b, b, b, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, approvingGates(), WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("pool driver test did not drain")
		}
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("engine did not enter after bootstrap")
	}
	select {
	case <-b.extraRenewal:
		t.Fatal("pool seam issued rolling renewal before its heartbeat acknowledgment")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	select {
	case <-b.finished:
	case <-time.After(time.Second):
		t.Fatal("pool driver failed to confirm completion")
	}
	if b.calls.Load() != 1 {
		t.Fatalf("pool added an independent renewal driver: calls=%d", b.calls.Load())
	}
}

func TestExecutionLoopSetupErrorClosesCapabilities(t *testing.T) {
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{Lease: executor.LeaseRef{Token: "unresolved-private", Generation: "epoch"}}, nil, nil)
	defer h.Retire()
	var calls atomic.Int32
	w := NewWorkerLoop(nil, nil, nil, func(string) (executor.RuntimeEngine, error) { calls.Add(1); return &workerStubEngine{}, nil }, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	scoped := w.executionLoop(h)
	if _, err := scoped.engineFactory("engine"); err == nil || calls.Load() != 0 {
		t.Fatalf("setup error exposed unguarded factory: err=%v calls=%d", err, calls.Load())
	}
	if scoped.workflowRunner != nil || h.LossError() == nil {
		t.Fatal("unresolved setup retained execution capability")
	}
}
