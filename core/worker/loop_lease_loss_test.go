package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type lossLoopBackend struct {
	closed              chan struct{}
	mu                  sync.Mutex
	leases              []*executor.TaskLease
	polls               int
	finished            chan struct{}
	entered             chan struct{}
	events              chan executor.LeaseLoss
	progressAfterLoss   atomic.Int32
	lost                atomic.Bool
	gateWritesAfterLoss atomic.Int32
}

func (b *lossLoopBackend) LeaseTask(context.Context) (*executor.TaskLease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.polls++
	if len(b.leases) == 0 {
		if b.polls == 3 {
			close(b.finished)
		}
		return nil, executor.ErrNoTasks
	}
	lease := b.leases[0]
	b.leases = b.leases[1:]
	return lease, nil
}
func (b *lossLoopBackend) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	return RegisterResponse{Accepted: true, HeartbeatInterval: fixtureHeartbeatInterval}, nil
}
func (b *lossLoopBackend) Heartbeat(context.Context) (HeartbeatResponse, error) {
	select {
	case <-b.entered:
		return HeartbeatResponse{OK: true, LostLeases: []executor.LeaseLoss{{ExecutionID: "run-a", TaskID: "task-a", Lease: executor.LeaseRef{Token: "token-a", Generation: "1"}, Reason: executor.LeaseLossOwnerMismatch}}}, nil
	default:
		return HeartbeatResponse{OK: true}, nil
	}
}
func (b *lossLoopBackend) Close() error {
	if b.closed != nil {
		close(b.closed)
	}
	return nil
}
func (b *lossLoopBackend) AckTask(context.Context, string) error { return nil }
func (b *lossLoopBackend) Progress(_ context.Context, token string, _ int, _ string) error {
	if token == "token-a" && b.lost.Load() {
		b.progressAfterLoss.Add(1)
	}
	return nil
}
func (b *lossLoopBackend) Complete(context.Context, string, executor.RunResult) error { return nil }
func (b *lossLoopBackend) Fail(context.Context, string, string) error                 { return nil }
func (b *lossLoopBackend) Escalate(context.Context, string, executor.EscalationEvent) error {
	return nil
}

type lossLoopEngine struct {
	backend *lossLoopBackend
	drain   <-chan struct{}
	calls   *atomic.Int32
}

func (e lossLoopEngine) Execute(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.calls.Add(1)
	if lease.TaskID == "task-a" {
		close(e.backend.entered)
		<-ctx.Done()
		e.backend.lost.Store(true)
		<-e.drain
	}
	return gate.StageOutput{Data: "evidence"}, nil
}

func TestWorkerLoopLeaseLossReturnsPermitAndKeepsPolling(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	drain := make(chan struct{})
	var closeOnce sync.Once
	closeDrain := func() { closeOnce.Do(func() { close(drain) }) }
	defer closeDrain()
	leaseA := &executor.TaskLease{Run: fixtureRun("token-a", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-a", ExecutionID: "run-a", LeaseToken: "token-a", RequiredEngine: "engine", Contract: executor.TaskContract{GateNames: []string{"inspect"}}}
	leaseB := &executor.TaskLease{Run: fixtureRun("token-b", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-b", ExecutionID: "run-b", LeaseToken: "token-b", RequiredEngine: "engine", Contract: executor.TaskContract{GateNames: []string{"inspect"}}}
	backend := &lossLoopBackend{leases: []*executor.TaskLease{leaseA, leaseB}, finished: make(chan struct{}), entered: make(chan struct{}), events: make(chan executor.LeaseLoss, 4)}
	var engines, gates atomic.Int32
	runner := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		gates.Add(1)
		return approveResult(names[0]), nil
	}}
	loop := newTestWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) {
		return lossLoopEngine{backend: backend, drain: drain, calls: &engines}, nil
	}, &wfMockProvisioner{rootDir: t.TempDir()}, runner, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, _ string) {
		select {
		case backend.events <- loss:
		default:
		}
	})
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-backend.finished:
	case <-time.After(3 * time.Second):
		t.Fatal("lost lease retained permit; polling did not resume while old execution drained")
	}
	if engines.Load() != 2 || gates.Load() != 1 || backend.progressAfterLoss.Load() != 0 {
		t.Fatalf("wired runner admitted post-loss effects: engines=%d gates=%d progress=%d", engines.Load(), gates.Load(), backend.progressAfterLoss.Load())
	}
	select {
	case loss := <-backend.events:
		if loss.ExecutionID != "run-a" || loss.Reason != executor.LeaseLossOwnerMismatch {
			t.Fatalf("wrong targeted revocation: %+v", loss)
		}
	case <-time.After(time.Second):
		t.Fatal("revocation not visible")
	}
	cancel()
	// Let the revoked invocation finish only after proving another lease ran.
	closeDrain()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not finish bounded drain")
	}
}

func TestWorkerShutdownReportsUnconfirmedDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	drain := make(chan struct{})
	backend := &lossLoopBackend{leases: []*executor.TaskLease{{Run: fixtureRun("token-a", "1"), LeaseGeneration: "1", TaskID: "task-a", ExecutionID: "run-a", LeaseToken: "token-a", RequiredEngine: "engine"}}, finished: make(chan struct{}), entered: make(chan struct{}), closed: make(chan struct{})}
	// AC 2: a bounded unknown-drain return is not process/task death. Release
	// this deliberately wedged Go fixture and join lifecycle shutdown before a
	// later test captures the global logger. Do not weaken the bound assertion.
	defer func() {
		close(drain)
		select {
		case <-backend.closed:
		case <-time.After(6 * time.Second):
			t.Error("fixture task did not join after drain release")
		}
	}()
	var calls atomic.Int32
	loop := newTestWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) {
		return lossLoopEngine{backend: backend, drain: drain, calls: &calls}, nil
	}, &wfMockProvisioner{rootDir: t.TempDir()}, nil, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-backend.entered:
	case <-time.After(time.Second):
		t.Fatal("engine not entered")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("unconfirmed execution drain reported success")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("unconfirmed execution drain exceeded bound")
	}
}

type refusingLossEngine struct{}

func (refusingLossEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	return gate.StageOutput{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: executor.LeaseLossOwnerMismatch}}
}
func TestWiredRuntimeLossDoesNotInventTerminalRefusal(t *testing.T) {
	backend := &lossLoopBackend{}
	loop := newTestWorkerLoop(backend, backend, nil, func(string) (executor.RuntimeEngine, error) { return refusingLossEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, nil, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	err := loop.runTask(context.Background(), &executor.TaskLease{Run: fixtureRun("token", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", LeaseToken: "token", ExecutionID: "run", RequiredEngine: "engine"})
	var terminal *executor.TerminalReportError
	if !errors.Is(err, executor.ErrLeaseLost) || errors.As(err, &terminal) {
		t.Fatalf("local loss fabricated terminal delivery failure: %v", err)
	}
}

func (b *lossLoopBackend) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}
func (b *lossLoopBackend) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	if record.TaskID == "task-a" && b.lost.Load() {
		b.gateWritesAfterLoss.Add(1)
	}
	return nil
}

type permitLoopEngine struct {
	backend             *lossLoopBackend
	aDrain, bDrain      <-chan struct{}
	bEntered, cEntered  chan struct{}
	aOnce, bOnce, cOnce *sync.Once
}

func (e permitLoopEngine) Execute(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	switch lease.TaskID {
	case "task-a":
		e.aOnce.Do(func() { close(e.backend.entered) })
		<-ctx.Done()
		<-e.aDrain
	case "task-b":
		e.bOnce.Do(func() { close(e.bEntered) })
		select {
		case <-e.bDrain:
		case <-ctx.Done():
		}
	case "task-c":
		e.cOnce.Do(func() { close(e.cEntered) })
	}
	return gate.StageOutput{}, nil
}
func TestWiredLoopPermitReleasedExactlyOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	aDrain, bDrain := make(chan struct{}), make(chan struct{})
	var closeA, closeB sync.Once
	defer closeA.Do(func() { close(aDrain) })
	defer closeB.Do(func() { close(bDrain) })
	backend := &lossLoopBackend{leases: []*executor.TaskLease{{Run: fixtureRun("token-a", "1"), LeaseGeneration: "1", TaskID: "task-a", ExecutionID: "run-a", LeaseToken: "token-a", RequiredEngine: "engine"}, {Run: fixtureRun("token-b", "1"), LeaseGeneration: "1", TaskID: "task-b", ExecutionID: "run-b", LeaseToken: "token-b", RequiredEngine: "engine"}, {Run: fixtureRun("token-c", "1"), LeaseGeneration: "1", TaskID: "task-c", ExecutionID: "run-c", LeaseToken: "token-c", RequiredEngine: "engine"}}, finished: make(chan struct{}), entered: make(chan struct{})}
	bEntered, cEntered := make(chan struct{}), make(chan struct{})
	var aOnce, bOnce, cOnce sync.Once
	loop := newTestWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) {
		return permitLoopEngine{backend, aDrain, bDrain, bEntered, cEntered, &aOnce, &bOnce, &cOnce}, nil
	}, &wfMockProvisioner{rootDir: t.TempDir()}, &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return &gate.RunResult{Accepted: true}, nil
	}}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-bEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("lost lease retained permit; polling did not resume while old execution drained")
	}
	closeA.Do(func() { close(aDrain) })
	deadline := time.Now().Add(time.Second)
	for {
		found := false
		for _, h := range loop.snapshotHandles() {
			if h.Binding().ExecutionID == "run-a" {
				found = true
			}
		}
		if !found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("old execution failed to retire")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-cEntered:
		t.Fatal("wired loop released permit more than once")
	case <-time.After(50 * time.Millisecond):
	}
	if len(loop.sem) != 1 {
		t.Fatal("wired loop released permit more than once")
	}
	closeB.Do(func() { close(bDrain) })
	select {
	case <-cEntered:
	case <-time.After(time.Second):
		t.Fatal("healthy holder did not return permit")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("wired loop did not drain")
	}
}

type refusingAckBackend struct{ *lossLoopBackend }

func (b refusingAckBackend) AckTask(ctx context.Context, _ string) error {
	binding, _ := executor.LeaseBindingFromContext(ctx)
	return &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: executor.LeaseLossOwnerMismatch}}
}
func TestWiredAckLossDoesNotInventTerminalRefusal(t *testing.T) {
	backend := refusingAckBackend{&lossLoopBackend{}}
	loop := newTestWorkerLoop(backend, backend, nil, func(string) (executor.RuntimeEngine, error) { return &workerStubEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, nil, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	err := loop.runTask(context.Background(), &executor.TaskLease{Run: fixtureRun("token", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", LeaseToken: "token", ExecutionID: "run", RequiredEngine: "engine"})
	var terminal *executor.TerminalReportError
	if !errors.Is(err, executor.ErrLeaseLost) || errors.As(err, &terminal) {
		t.Fatalf("local loss fabricated terminal delivery failure: %v", err)
	}
}

// A received cleanup failure must not retain the execution permit or masquerade
// as confirmation. Retry uses the original bound reporter, outside run guards.
type cleanupLoopBackend struct {
	*lossLoopBackend
	enteredCleanup chan struct{}
	allowCleanup   chan struct{}
	cleanupCalls   atomic.Int32
}

func (b *cleanupLoopBackend) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.ExecutionID != loss.ExecutionID || binding.TaskID != loss.TaskID || binding.Lease != loss.Lease {
		return errors.New("cleanup lost captured binding")
	}
	if b.cleanupCalls.Add(1) == 1 {
		close(b.enteredCleanup)
		select {
		case <-b.allowCleanup:
			return errors.New("cleanup store unavailable")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func TestWiredLossCleanupPendingRetriesWithoutHoldingSlot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	drain, allow := make(chan struct{}), make(chan struct{})
	var drainOnce, allowOnce sync.Once
	closeDrain := func() { drainOnce.Do(func() { close(drain) }) }
	closeAllow := func() { allowOnce.Do(func() { close(allow) }) }
	defer closeDrain()
	defer closeAllow()
	base := &lossLoopBackend{leases: []*executor.TaskLease{
		{Run: fixtureRun("token-a", "1"), LeaseGeneration: "1", TaskID: "task-a", ExecutionID: "run-a", LeaseToken: "token-a", RequiredEngine: "engine", Contract: executor.TaskContract{GateNames: []string{"inspect"}}},
		{Run: fixtureRun("token-b", "1"), LeaseGeneration: "1", TaskID: "task-b", ExecutionID: "run-b", LeaseToken: "token-b", RequiredEngine: "engine", Contract: executor.TaskContract{GateNames: []string{"inspect"}}},
	}, finished: make(chan struct{}), entered: make(chan struct{})}
	backend := &cleanupLoopBackend{lossLoopBackend: base, enteredCleanup: make(chan struct{}), allowCleanup: allow}
	var engines atomic.Int32
	loop := newTestWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) {
		return lossLoopEngine{backend: base, drain: drain, calls: &engines}, nil
	}, &wfMockProvisioner{rootDir: t.TempDir()}, &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	states := make(chan string, 8)
	loop.SetLeaseLossObserver(func(_ executor.LeaseLoss, state string) { states <- state })
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-backend.enteredCleanup:
	case <-time.After(3 * time.Second):
		t.Fatal("wired cleanup reporter was not invoked")
	}
	select {
	case <-base.finished:
	case <-time.After(3 * time.Second):
		t.Fatal("cleanup blocked permit return or polling")
	}
	if engines.Load() != 2 {
		t.Fatal("healthy holder did not execute while cleanup pending")
	}
	select {
	case state := <-states:
		if state != "cleanup_pending" {
			t.Fatalf("unconfirmed cleanup published %s", state)
		}
	case <-time.After(time.Second):
		t.Fatal("cleanup pending not visible")
	}
	closeAllow()
	confirmed := false
	deadline := time.After(3 * time.Second)
	for !confirmed {
		select {
		case state := <-states:
			confirmed = state == "confirmed"
		case <-deadline:
			t.Fatal("failed cleanup was not retried and confirmed")
		}
	}
	if backend.cleanupCalls.Load() != 2 {
		t.Fatalf("cleanup calls=%d; want one failure and one retry", backend.cleanupCalls.Load())
	}
	closeDrain()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("cleanup test did not drain")
	}
}

func TestHeartbeatLossRoutingRejectsUnusableEvidence(t *testing.T) {
	for _, kind := range []string{"targeted", "late", "not_ok", "error", "malformed", "mismatched"} {
		t.Run(kind, func(t *testing.T) {
			loop := newTestWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 2, time.Millisecond, time.Millisecond)
			_, a, captureErr := loop.captureExecution(context.Background(), &executor.TaskLease{Run: fixtureRun("token-a", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-a", ExecutionID: "run-a", LeaseToken: "token-a"}, nil)
			if captureErr != nil {
				t.Fatal(captureErr)
			}
			_, b, captureErr := loop.captureExecution(context.Background(), &executor.TaskLease{Run: fixtureRun("token-b", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task-b", ExecutionID: "run-b", LeaseToken: "token-b"}, nil)
			if captureErr != nil {
				t.Fatal(captureErr)
			}
			defer loop.retireExecution(a)
			defer loop.retireExecution(b)
			loss := executor.LeaseLoss{TaskID: "task-a", ExecutionID: "run-a", Lease: executor.LeaseRef{Token: "token-a", Generation: "1"}, Reason: executor.LeaseLossExpired}
			response := HeartbeatResponse{OK: true, LostLeases: []executor.LeaseLoss{loss}}
			var err error
			switch kind {
			case "late":
				response.LostLeases[0].ExecutionID = "retired-run"
			case "not_ok":
				response.OK = false
			case "error":
				err = errors.New("provider unavailable")
			case "malformed":
				response.LostLeases[0].Reason = "unknown"
			case "mismatched":
				response.LostLeases[0].Lease.Token = "foreign-token"
			}
			loop.consumeHeartbeat(response, err)
			switch kind {
			case "targeted":
				if a.Active() || !b.Active() {
					t.Fatal("targeted heartbeat revoked wrong acquisition")
				}
			case "late":
				if !a.Active() || !b.Active() {
					t.Fatal("late heartbeat revoked replacement")
				}
			default:
				if a.Active() || b.Active() {
					t.Fatal("unusable heartbeat left execution authority open")
				}
				var lost *executor.LeaseLostError
				if !errors.As(a.LossError(), &lost) || lost.Loss.Reason != executor.LeaseLossHeartbeatRefused {
					t.Fatal("unusable heartbeat lost structured refusal reason")
				}
			}
		})
	}
}

func TestGenericHeartbeatRefusalRevokesSettling(t *testing.T) {
	for _, kind := range []string{"not_ok", "error", "malformed", "mismatched", "healthy"} {
		t.Run(kind, func(t *testing.T) {
			loop := newTestWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			releases := 0
			_, h, captureErr := loop.captureExecution(context.Background(), &executor.TaskLease{Run: fixtureRun("token", "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "task", ExecutionID: "run", LeaseToken: "token"}, func() { releases++ })
			if captureErr != nil {
				t.Fatal(captureErr)
			}
			defer loop.retireExecution(h)
			if err := h.BeginSettling(); err != nil {
				t.Fatal(err)
			}
			response := HeartbeatResponse{OK: true}
			var err error
			switch kind {
			case "not_ok":
				response.OK = false
			case "error":
				err = errors.New("provider unavailable")
			case "malformed":
				response.LostLeases = []executor.LeaseLoss{{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "token", Generation: "1"}, Reason: "unknown"}}
			case "mismatched":
				response.LostLeases = []executor.LeaseLoss{{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "foreign", Generation: "1"}, Reason: executor.LeaseLossExpired}}
			}
			loop.consumeHeartbeat(response, err)
			if kind == "healthy" {
				if h.LossError() != nil || releases != 0 {
					t.Fatal("healthy heartbeat revoked settling holder")
				}
				return
			}
			var lost *executor.LeaseLostError
			if !errors.As(h.LossError(), &lost) || lost.Loss.Reason != executor.LeaseLossHeartbeatRefused || releases != 1 {
				t.Fatalf("generic heartbeat left settling lease authorized: loss=%v releases=%d", h.LossError(), releases)
			}
			loop.consumeHeartbeat(response, err)
			if releases != 1 {
				t.Fatal("duplicate refusal released permit twice")
			}
		})
	}
}

func TestTasklessHeartbeatLossTargetsOnlyItsExecution(t *testing.T) {
	loop := newTestWorkerLoop(nil, nil, nil, nil, nil, nil, WorkerIdentity{}, 2, time.Millisecond, time.Millisecond)
	capture := func(token, executionID, taskID string) *LeaseHandle {
		t.Helper()
		_, handle, err := loop.captureExecution(t.Context(), &executor.TaskLease{
			Run: fixtureRun(token, "1"), LeaseToken: token, LeaseGeneration: "1",
			ExecutionID: executionID, TaskID: taskID,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { loop.retireExecution(handle) })
		return handle
	}
	target := capture("taskless-token", "taskless-execution", "")
	other := capture("other-token", "other-execution", "task")
	loop.consumeHeartbeat(HeartbeatResponse{OK: true, LostLeases: []executor.LeaseLoss{{
		ExecutionID: target.Binding().ExecutionID, Lease: target.Binding().Lease, Reason: executor.LeaseLossExpired,
	}}}, nil)
	var loss *executor.LeaseLostError
	if !errors.As(target.LossError(), &loss) || loss.Loss.Reason != executor.LeaseLossExpired || !other.Active() {
		t.Fatalf("taskless loss routed incorrectly: target=%v other active=%t", target.LossError(), other.Active())
	}
}
