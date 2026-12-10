package worker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestTerminalJoinBlockedLossObserverDoesNotDelayRevocation(t *testing.T) {
	entered, abort, retired, released := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "observer-task", ExecutionID: "observer-run", Lease: executor.LeaseRef{Token: "observer-row", Generation: "1"}}, func() { close(released) }, func(executor.LeaseLoss) {
		close(entered)
		select {
		case <-retired:
		case <-abort:
		}
	})
	providerEntered, providerRelease := make(chan struct{}), make(chan struct{})
	var releaseOnce, abortOnce sync.Once
	releaseProvider := func() { releaseOnce.Do(func() { close(providerRelease) }) }
	releaseObserver := func() { abortOnce.Do(func() { close(abort) }) }
	defer releaseProvider()
	defer releaseObserver()
	c := newRenewalController(h, renewalFunc(func(context.Context, executor.LeaseRef) (LeaseRenewal, error) {
		close(providerEntered)
		<-providerRelease
		b := h.Binding()
		return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{Lease: b.Lease, TaskID: b.TaskID, ExecutionID: b.ExecutionID, Reason: executor.LeaseLossOwnerMismatch}}
	}), 50*time.Millisecond)
	c.validity = time.Minute
	c.deadline = time.Now().Add(time.Minute)
	h.renewal = c
	defer c.stop()
	renewalDone := make(chan error, 1)
	go func() { renewalDone <- c.renew(false, false) }()
	waitRenewalSignal(t, providerEntered, "provider not entered")
	releaseProvider()
	waitRenewalSignal(t, entered, "matching loss did not enter observer")
	select {
	case <-released:
	default:
		t.Error("revocation did not return permit before observer")
	}
	if h.Context().Err() == nil {
		t.Error("revocation did not cancel before observer")
	}
	joined := make(chan error, 1)
	go func() { joined <- h.BeginSettling() }()
	go func() { h.Retire(); close(retired) }()
	if err := awaitRenewalResult(t, joined); !errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("terminal join did not preserve matching loss: %v", err)
	}
	if err := awaitRenewalResult(t, renewalDone); !errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("renewal waited for blocked loss observer: %v", err)
	}
	releaseObserver()
	waitRenewalSignal(t, retired, "retirement did not finish after observer release")
}

func TestTerminalJoinDeadlineRecordsUndeliveredTask(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "join-task", ExecutionID: "join-run", Lease: executor.LeaseRef{Token: "join-row", Generation: "1"}}, nil, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		close(entered)
		<-release
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	}), 20*time.Second)
	c.validity = time.Minute
	c.deadline = time.Now().Add(time.Minute)
	h.renewal = c
	done := make(chan error, 1)
	go func() { done <- c.renew(false, false) }()
	<-entered
	localDone := make(chan struct{})
	defer close(localDone)
	h.mu.Lock()
	h.attemptDone = localDone
	h.mu.Unlock()
	started := make(chan struct{}, 1)
	deadlineSignal := make(chan time.Time, 1)
	h.joinStarted = started
	h.joinDeadlineSignal = deadlineSignal
	result := make(chan error, 1)
	var submitted atomic.Int32
	source := guardTaskSource(&terminalCountingSource{calls: &submitted}, h)
	go func() {
		result <- source.Complete(h.Context(), h.binding.Lease.Token, executor.RunResult{Success: true})
	}()
	waitRenewalSignal(t, started, "terminal join did not begin")
	deadlineSignal <- time.Now()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "join-task") {
			t.Errorf("join deadline must name the undelivered task: %v", err)
		}
		if errors.Is(err, executor.ErrLeaseLost) {
			t.Errorf("join deadline invented lease loss: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Error("join exceeded its delivery deadline")
	}
	if submitted.Load() != 0 {
		t.Error("join deadline allowed terminal provider entry")
	}
	if h.LossError() != nil {
		t.Error("healthy join deadline recorded lease loss")
	}
	close(release)
	<-done
	c.stop()
	h.Retire()
}

type deliveryBackend struct {
	lease       *executor.TaskLease
	polled      atomic.Int32
	entered     chan context.Context
	release     chan struct{}
	releaseOnce sync.Once
	complete    atomic.Int32
	reports     atomic.Int32
	ignore      bool
	closed      chan struct{}
}

func (b *deliveryBackend) unblock() { b.releaseOnce.Do(func() { close(b.release) }) }
func (b *deliveryBackend) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	if b.polled.Add(1) == 1 && b.lease != nil {
		return b.lease, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (*deliveryBackend) AckTask(context.Context, string) error                            { return nil }
func (*deliveryBackend) Progress(context.Context, string, int, string) error              { return nil }
func (*deliveryBackend) EnterWorkflowState(context.Context, string, string, string) error { return nil }
func (*deliveryBackend) RecordGateEvaluation(context.Context, executor.GateEvaluationRecord) error {
	return nil
}
func (b *deliveryBackend) held(ctx context.Context) error {
	b.entered <- ctx
	if b.ignore {
		<-b.release
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return ctx.Err()
	}
}
func (b *deliveryBackend) Complete(ctx context.Context, _ string, _ executor.RunResult) error {
	b.reports.Add(1)
	if err := b.held(ctx); err != nil {
		return err
	}
	b.complete.Add(1)
	return nil
}
func (b *deliveryBackend) Fail(context.Context, string, string) error { b.reports.Add(1); return nil }
func (b *deliveryBackend) Escalate(ctx context.Context, _ string, _ executor.EscalationEvent) error {
	b.reports.Add(1)
	return b.held(ctx)
}
func (*deliveryBackend) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	return RegisterResponse{Accepted: true, HeartbeatInterval: time.Second}, nil
}
func (*deliveryBackend) Heartbeat(context.Context) (HeartbeatResponse, error) {
	return HeartbeatResponse{OK: true}, nil
}
func (b *deliveryBackend) Close() error { close(b.closed); return nil }
func deliveryLoop(t *testing.T, workflow bool, ignore bool) (*WorkerLoop, *deliveryBackend) {
	t.Helper()
	lease := terminalLease()
	lease.TaskID = "delivery-task"
	lease.ExecutionID = "delivery-run"
	lease.Contract.ExecutionTimeout = 0
	if !workflow {
		lease.Workflow = nil
	}
	b := &deliveryBackend{lease: lease, entered: make(chan context.Context, 1), release: make(chan struct{}), ignore: ignore, closed: make(chan struct{})}
	w := newTestWorkerLoop(b, b, b, func(string) (executor.RuntimeEngine, error) { return &workerStubEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	return w, b
}
func deliveryEntry(t *testing.T, b *deliveryBackend) context.Context {
	t.Helper()
	select {
	case ctx := <-b.entered:
		return ctx
	case <-time.After(3 * time.Second):
		b.unblock()
		t.Fatal("determined terminal provider not entered")
		return nil
	}
}
func TestWorkflowPendingCompleteSurvivesShutdown(t *testing.T) { testDeliverySurvivesShutdown(t, true) }
func TestWorkerRuntimeDeterminedCompleteSurvivesShutdown(t *testing.T) {
	testDeliverySurvivesShutdown(t, false)
}
func testDeliverySurvivesShutdown(t *testing.T, workflow bool) {
	w, b := deliveryLoop(t, workflow, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	reportCtx := deliveryEntry(t, b)
	cancel()
	select {
	case <-reportCtx.Done():
		t.Error("local shutdown cancelled the determined terminal report")
	case <-time.After(100 * time.Millisecond):
	}
	b.unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("delivered outcome returned Run error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("worker did not drain")
	}
	if b.complete.Load() != 1 {
		t.Errorf("determined completion was lost: accepted=%d", b.complete.Load())
	}
}
func TestWorkerShutdownUndeliveredTaskReturnsError(t *testing.T) {
	for _, ignore := range []bool{false, true} {
		name := "context_respecting"
		if ignore {
			name = "context_ignoring"
		}
		t.Run(name, func(t *testing.T) {
			w, b := deliveryLoop(t, false, ignore)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer b.unblock()
			done := make(chan error, 1)
			go func() { done <- w.Run(ctx) }()
			deliveryEntry(t, b)
			if !ignore {
				<-time.After(250 * time.Millisecond)
			}
			cancel()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), b.lease.TaskID) {
					t.Errorf("Run must name its undelivered task: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Error("Run exceeded its drain budget")
			}
			if !ignore && len(w.snapshotHandles()) != 0 {
				t.Error("context-respecting undelivered report did not retire before Run returned")
			}
			b.unblock()
			select {
			case <-b.closed:
			case <-time.After(2 * time.Second):
				t.Error("provider teardown did not drain")
			}
		})
	}
}
func TestWorkerStartupExpiredCheckpointUndeliveredEscalationNamesTask(t *testing.T) {
	w, b := deliveryLoop(t, false, true)
	b.lease = nil
	store := newResumeMockCheckpointStore()
	store.add(executor.GateCheckpoint{TaskID: "prune-task", LeaseToken: "prune-token", LeaseGeneration: "1", ExecutionID: "prune-run", ExpiresAt: time.Now().Add(-time.Hour)})
	w.SetCheckpointStore(store)
	w.leaser.(*fixtureRenewalLeaser).resolver = store
	var work atomic.Int32
	w.engineFactory = func(string) (executor.RuntimeEngine, error) { work.Add(1); return &workerStubEngine{}, nil }
	w.gateRunner = &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		work.Add(1)
		return &gate.RunResult{Accepted: true}, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	deliveryEntry(t, b)
	cancel()
	returned := false
	select {
	case err := <-done:
		returned = true
		if err == nil || !strings.Contains(err.Error(), "prune-task") {
			t.Errorf("prune Run error must name its undelivered task: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Error("pre-capture prune report prevented bounded Run return")
	}
	// The prune reports under its bound saved acquisition, which is held only
	// while that report is undelivered; it admits no other work or polling.
	if work.Load() != 0 || b.polled.Load() != 0 {
		t.Errorf("unusable startup checkpoint admitted later work: work=%d polled=%d", work.Load(), b.polled.Load())
	}
	b.unblock()
	if !returned {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("startup fixture did not drain")
		}
	}
	select {
	case <-b.closed:
	case <-time.After(2 * time.Second):
		t.Error("startup teardown did not drain")
	}
	if handles := len(w.snapshotHandles()); handles != 0 {
		t.Errorf("bound prune acquisition retained after drain: %d", handles)
	}
	if work.Load() != 0 || b.polled.Load() != 0 {
		t.Error("unusable startup checkpoint admitted later work after prune")
	}
}

type deliveryOutputEngine struct{ release <-chan struct{} }

func (e *deliveryOutputEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	select {
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	case <-e.release:
		return gate.StageOutput{Data: "done"}, nil
	}
}
func (*deliveryOutputEngine) OutputTail() string { return "ordinary output" }

type deliveryOutputBackend struct {
	*deliveryBackend
	outputEntered chan context.Context
}

func (b *deliveryOutputBackend) ReportOutput(ctx context.Context, _, _ string) error {
	select {
	case b.outputEntered <- ctx:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}
func TestWorkerFlatAdmittedOutputCancelsBeforeDelivery(t *testing.T) {
	testAdmittedOutputCancellation(t, false)
}
func TestWorkflowAdmittedOutputCancelsBeforeDelivery(t *testing.T) {
	testAdmittedOutputCancellation(t, true)
}
func testAdmittedOutputCancellation(t *testing.T, workflow bool) {
	previous := executor.OutputFlushInterval
	executor.OutputFlushInterval = time.Millisecond
	defer func() { executor.OutputFlushInterval = previous }()
	w, original := deliveryLoop(t, workflow, false)
	b := &deliveryOutputBackend{deliveryBackend: original, outputEntered: make(chan context.Context, 1)}
	engineRelease := make(chan struct{})
	w.reporter = b
	w.engineFactory = func(string) (executor.RuntimeEngine, error) { return &deliveryOutputEngine{engineRelease}, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	var outputCtx context.Context
	select {
	case outputCtx = <-b.outputEntered:
	case <-time.After(2 * time.Second):
		close(engineRelease)
		t.Fatal("guarded output was not admitted")
	}
	close(engineRelease)
	reportCtx := deliveryEntry(t, b.deliveryBackend)
	if outputCtx.Err() == nil {
		t.Error("guarded ordinary output context remains live at readiness")
	}
	cancel()
	select {
	case <-reportCtx.Done():
		t.Error("flat determined completion lost local delivery permission")
	case <-time.After(100 * time.Millisecond):
	}
	b.unblock()
	if err := <-done; err != nil {
		t.Errorf("flat delivery Run error: %v", err)
	}
	if b.complete.Load() != 1 {
		t.Error("flat determined completion was not accepted")
	}
}
func TestTerminalDeliveryProviderLossRevokesImmediately(t *testing.T) {
	for _, reason := range []executor.LeaseLossReason{executor.LeaseLossOwnerMismatch, executor.LeaseLossCancelled, executor.LeaseLossHeartbeatRefused, executor.LeaseLossRenewalRefused, executor.LeaseLossExpired} {
		t.Run(string(reason), func(t *testing.T) {
			w, b := deliveryLoop(t, false, false)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer b.unblock()
			done := make(chan error, 1)
			go func() { done <- w.Run(ctx) }()
			reportCtx := deliveryEntry(t, b)
			handles := w.snapshotHandles()
			if len(handles) != 1 {
				t.Fatal("missing captured execution")
			}
			returnedPermit := make(chan struct{})
			originalRelease := handles[0].release
			handles[0].release = func() { originalRelease(); close(returnedPermit) }
			handles[0].Lose(reason, errors.New("provider loss"))
			select {
			case <-reportCtx.Done():
			case <-time.After(time.Second):
				t.Error("provider loss waited for the delivery window")
			}
			select {
			case <-returnedPermit:
			default:
				t.Error("provider loss did not return permit immediately")
			}
			b.unblock()
			cancel()
			<-done
			if b.complete.Load() != 0 {
				t.Error("provider loss allowed completion")
			}
		})
	}
}
func TestWorkerShutdownUnfinishedWorkCancelsImmediately(t *testing.T) {
	w, b := deliveryLoop(t, false, false)
	entered := make(chan context.Context, 1)
	w.engineFactory = func(string) (executor.RuntimeEngine, error) {
		return workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
			entered <- ctx
			<-ctx.Done()
			return gate.StageOutput{}, ctx.Err()
		}), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case engineCtx := <-entered:
		cancel()
		select {
		case <-engineCtx.Done():
		case <-time.After(time.Second):
			t.Error("unfinished execution ignored shutdown")
		}
	case <-time.After(time.Second):
		t.Fatal("engine not entered")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("unfinished execution did not drain immediately")
	}
	if b.complete.Load() != 0 {
		t.Error("unfinished execution submitted completion")
	}
}

type workerRuntimeEngineFunc func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error)

func (f workerRuntimeEngineFunc) Execute(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
	return f(ctx, l, w)
}

type deliveryNotificationBackend struct {
	*deliveryBackend
	entry  bool
	called atomic.Bool
}

func (b *deliveryNotificationBackend) EnterWorkflowState(ctx context.Context, _, _, state string) error {
	if b.entry && state == "checked" {
		b.called.Store(true)
		return b.held(ctx)
	}
	return nil
}
func (b *deliveryNotificationBackend) Progress(ctx context.Context, _ string, _ int, message string) error {
	if !b.entry && strings.Contains(message, `"workflow_state":"checked"`) {
		b.called.Store(true)
		return b.held(ctx)
	}
	return nil
}
func TestWorkflowTerminalEntrySurvivesShutdown(t *testing.T) {
	testWorkflowNotificationShutdown(t, true)
}
func TestWorkflowTerminalProgressSurvivesShutdown(t *testing.T) {
	testWorkflowNotificationShutdown(t, false)
}
func testWorkflowNotificationShutdown(t *testing.T, entry bool) {
	w, b := deliveryLoop(t, true, false)
	notification := &deliveryNotificationBackend{deliveryBackend: b, entry: entry}
	w.reporter = notification
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	notifyCtx := deliveryEntry(t, b)
	if !notification.called.Load() {
		t.Error("final notification method was not preserved")
	}
	cancel()
	select {
	case <-notifyCtx.Done():
		t.Error("local shutdown cancelled frozen final notification")
	case <-time.After(100 * time.Millisecond):
	}
	b.unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("final notification delivery Run error: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("final notification did not drain")
	}
	if b.complete.Load() != 1 {
		t.Error("final notification shutdown lost determined completion")
	}
}

type deliveryAuditBackend struct {
	*deliveryBackend
	audit func(context.Context) error
}

func (b *deliveryAuditBackend) RecordGateEvaluation(ctx context.Context, _ executor.GateEvaluationRecord) error {
	return b.audit(ctx)
}
func TestTerminalDeliveryStartsAfterFinalAudit(t *testing.T) {
	for _, stage := range []string{"engine", "gate", "audit"} {
		t.Run(stage, func(t *testing.T) {
			w, b := deliveryLoop(t, true, false)
			entered := make(chan context.Context, 1)
			hold := func(ctx context.Context) error { entered <- ctx; <-ctx.Done(); return ctx.Err() }
			switch stage {
			case "engine":
				w.engineFactory = func(string) (executor.RuntimeEngine, error) {
					return workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
						return gate.StageOutput{}, hold(ctx)
					}), nil
				}
			case "gate":
				w.gateRunner = &wfMockGateRunner{fn: func(ctx context.Context, _ []string, _ gate.StageOutput) (*gate.RunResult, error) {
					return nil, hold(ctx)
				}}
			case "audit":
				w.reporter = &deliveryAuditBackend{b, hold}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer b.unblock()
			done := make(chan error, 1)
			go func() { done <- w.Run(ctx) }()
			select {
			case workCtx := <-entered:
				cancel()
				select {
				case <-workCtx.Done():
				case <-time.After(time.Second):
					t.Error("terminal readiness preceded mandatory work acknowledgment")
				}
			case <-time.After(time.Second):
				cancel()
				b.unblock()
				t.Error("mandatory work was denied before outcome readiness")
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("mandatory unfinished work acquired a delivery window")
			}
			if b.reports.Load() != 0 {
				t.Error("terminal report admitted before required work completed")
			}
		})
	}
}
func TestTerminalDeliveryAuditFailureDoesNotReport(t *testing.T) {
	w, b := deliveryLoop(t, true, false)
	entered := make(chan struct{})
	w.reporter = &deliveryAuditBackend{b, func(context.Context) error { close(entered); return errors.New("audit not recorded") }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("audit provider not entered")
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	cutoff := time.After(time.Second)
waiting:
	for b.polled.Load() < 2 {
		select {
		case <-b.entered:
			break waiting
		case <-tick.C:
		case <-cutoff:
			t.Error("audit recovery did not finish its attempt")
			break waiting
		}
	}
	cancel()
	b.unblock()
	<-done
	if b.reports.Load() != 0 {
		t.Error("audit recovery authorized terminal reporting")
	}
	prov := w.provisioner.(*wfMockProvisioner)
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if prov.cleanedUp != 0 {
		t.Error("audit recovery authorized workspace cleanup")
	}
}
func TestTerminalDeliveryIndependentDeadlineWins(t *testing.T) {
	w, b := deliveryLoop(t, false, false)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	defer b.unblock()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	reportCtx := deliveryEntry(t, b)
	if deadline, ok := reportCtx.Deadline(); !ok || deadline.After(time.Now().Add(250*time.Millisecond)) {
		t.Error("delivery detached the independent caller deadline")
	}
	select {
	case <-reportCtx.Done():
	case <-time.After(time.Second):
		t.Error("independent deadline waited for the delivery window")
	}
	b.unblock()
	<-done
	if b.complete.Load() != 0 {
		t.Error("independent deadline allowed completion")
	}
}
func TestWorkflowShutdownBeforeOutcomeControl(t *testing.T) {
	TestTerminalDeliveryStartsAfterFinalAudit(t)
}
func TestWorkerRuntimeUnfinishedWorkCancelsImmediately(t *testing.T) {
	TestWorkerShutdownUnfinishedWorkCancelsImmediately(t)
}
func TestWorkflowPendingCompleteLeaseLossControl(t *testing.T) {
	TestTerminalDeliveryProviderLossRevokesImmediately(t)
}

func TestTerminalAttemptPublicationClosesAdmissionRace(t *testing.T) {
	h := newLeaseHandle(context.Background(), executor.LeaseBinding{TaskID: "publication-task", ExecutionID: "publication-run", Lease: executor.LeaseRef{Token: "publication-row", Generation: "1"}}, nil, nil)
	defer h.Retire()
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	}), time.Second)
	defer c.stop()
	c.validity = time.Minute
	c.deadline = time.Now().Add(time.Minute)
	h.renewal = c
	renewalDone := make(chan error, 1)
	go func() { renewalDone <- c.renew(false, false) }()
	waitRenewalSignal(t, entered, "renewal admission not reached")
	h.mu.Lock()
	attemptDone := h.attemptDone
	h.mu.Unlock()
	if attemptDone == nil {
		t.Fatal("provider entered before local attempt publication")
	}
	queued := make(chan error, 1)
	go func() { queued <- c.renew(false, false) }()
	terminalDone := make(chan error, 1)
	go func() { terminalDone <- h.beginTerminal(executor.TerminalReportComplete) }()
	if err := awaitRenewalResult(t, terminalDone); err != nil {
		t.Fatalf("terminal did not join published attempt: %v", err)
	}
	select {
	case <-attemptDone:
	default:
		t.Fatal("terminal reservation escaped local attempt completion")
	}
	if err := awaitRenewalResult(t, renewalDone); err != nil {
		t.Fatal(err)
	}
	if err := awaitRenewalResult(t, queued); err != nil {
		t.Fatal(err)
	}
	_ = c.renew(false, false)
	if calls.Load() != 1 {
		t.Error("settling admitted a queued renewal")
	}
}

func TestWorkflowFinalOutcomeUsesOneWindow(t *testing.T) {
	for _, path := range []string{"initial", "target", "declared", "failure", "handler"} {
		t.Run(path, func(t *testing.T) {
			w, b := deliveryLoop(t, true, false)
			switch path {
			case "initial":
				b.lease.Workflow.StartState = "checked"
			case "declared":
				b.lease.Workflow.TargetState = "later"
				b.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "- {name: checked, terminal: true, terminal_kind: success}", "- {name: checked, terminal: true, terminal_kind: success}\n - {name: later, terminal: true, terminal_kind: success}", 1)
			case "failure":
				b.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "terminal_kind: success", "terminal_kind: failure", 1)
			case "handler":
				b.lease.Workflow.ProcessYAML = strings.Replace(terminalProcess, "- {name: checked, terminal: true, terminal_kind: success}", "- {name: checked, escalation_handler: pause}\n - {name: finished, terminal: true, terminal_kind: success}", 1)
			}
			w.reporter = &deliveryNotificationBackend{deliveryBackend: b, entry: true}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer b.unblock()
			done := make(chan error, 1)
			go func() { done <- w.Run(ctx) }()
			finalCtx := deliveryEntry(t, b)
			cancel()
			select {
			case <-finalCtx.Done():
				t.Error("final outcome did not reserve one window before entry")
			case <-time.After(100 * time.Millisecond):
			}
			b.unblock()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("final outcome was undelivered: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Fatal("final outcome did not drain")
			}
			if b.reports.Load() != 1 {
				t.Errorf("final outcome report count=%d want one", b.reports.Load())
			}
		})
	}
}

// terminalCountingSource has no ordinary effects in this guard-only schedule.
type terminalCountingSource struct {
	executor.TaskSource
	calls *atomic.Int32
}

func (s *terminalCountingSource) Complete(context.Context, string, executor.RunResult) error {
	s.calls.Add(1)
	return nil
}
