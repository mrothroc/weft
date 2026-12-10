package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

type renewalClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *renewalClock) read() time.Time         { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *renewalClock) advance(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

type renewalLoopBridge struct {
	b       *daemonWorkerBackend
	clock   *renewalClock
	grants  *atomic.Int32
	renewed chan time.Time
	polled  chan time.Time
	granted chan struct{}
}

func (b *renewalLoopBridge) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	native, originErr := procidentity.ProcessHostIdentity(ctx)
	if originErr != nil {
		return nil, originErr
	}
	params, err := json.Marshal(public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: native, RunContractVersion: 1})
	if err != nil {
		return nil, err
	}
	raw, err := b.b.handleLease(ctx, params)
	if err != nil {

		select {
		case b.polled <- b.clock.read():
		default:
		}
		return nil, executor.ErrNoTasks
	}
	var lease public.WorkerLeaseResult
	if err = json.Unmarshal(raw, &lease); err != nil {
		return nil, err
	}
	b.grants.Add(1)
	select {
	case b.granted <- struct{}{}:
	default:
	}
	copy := lease.ToTaskLease()
	return &copy, nil
}
func (b *renewalLoopBridge) Register(ctx context.Context, id worker.WorkerIdentity) (worker.RegisterResponse, error) {
	raw, _ := json.Marshal(daemonproto.WorkerRegisterParams{Identity: id})
	_, err := b.b.handleRegister(ctx, raw)
	if err == nil {
		err = b.b.ownerLeaser().ConfigureLeaseClock(5*time.Second, b.clock.read)
	}
	return worker.RegisterResponse{Accepted: err == nil, WorkerID: id.WorkerID, HeartbeatInterval: time.Second}, err
}
func (b *renewalLoopBridge) Heartbeat(ctx context.Context) (worker.HeartbeatResponse, error) {
	raw, err := b.b.handleHeartbeat(ctx, nil)
	var out worker.HeartbeatResponse
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}
func (b *renewalLoopBridge) Close() error { return nil }
func (b *renewalLoopBridge) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	raw, _ := json.Marshal(public.BindingFromContext(ctx))
	out, err := b.b.handleRenew(ctx, raw)
	var ack worker.LeaseRenewal
	if err == nil {
		err = json.Unmarshal(out, &ack)
	}
	if err == nil {
		select {
		case b.renewed <- ack.ServerTime:
		default:
		}
	}
	return ack, public.DecodeRenewalError(ctx, err)
}
func (b *renewalLoopBridge) DeclineLease(ctx context.Context, ref executor.LeaseRef) error {
	raw, _ := json.Marshal(public.BindingFromContext(ctx))
	_, err := b.b.handleDecline(ctx, raw)
	return err
}
func (b *renewalLoopBridge) AckTask(ctx context.Context, token string) error {
	raw, _ := json.Marshal(daemonproto.LeaseTokenParams{WorkerExecutionBinding: public.BindingFromContext(ctx), LeaseToken: token})
	_, err := b.b.handleAck(ctx, raw)
	return err
}
func (b *renewalLoopBridge) Progress(ctx context.Context, token string, pct int, msg string) error {
	raw, _ := json.Marshal(daemonproto.WorkerProgressParams{WorkerExecutionBinding: public.BindingFromContext(ctx), LeaseToken: token, Percentage: pct, Message: msg})
	_, err := b.b.handleProgress(ctx, raw)
	return err
}
func (b *renewalLoopBridge) Complete(ctx context.Context, token string, result executor.RunResult) error {
	raw, _ := json.Marshal(public.WorkerCompleteParams{WorkerExecutionBinding: public.BindingFromContext(ctx), LeaseToken: token, Result: result})
	_, err := b.b.handleComplete(ctx, raw)
	return err
}
func (b *renewalLoopBridge) Fail(ctx context.Context, token, reason string) error {
	raw, _ := json.Marshal(public.WorkerFailParams{WorkerExecutionBinding: public.BindingFromContext(ctx), LeaseToken: token, Reason: reason})
	_, err := b.b.handleFail(ctx, raw)
	return err
}
func (b *renewalLoopBridge) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	raw, _ := json.Marshal(public.WorkerEscalateParams{WorkerExecutionBinding: public.BindingFromContext(ctx), LeaseToken: token, Event: event})
	_, err := b.b.handleEscalate(ctx, raw)
	return err
}

type renewalWorkspace struct{ root string }

func (p renewalWorkspace) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root}, nil
}
func (p renewalWorkspace) Cleanup(context.Context, *executor.Workspace) error { return nil }

type renewalHoldingEngine struct {
	calls   *atomic.Int32
	started chan struct{}
	release <-chan struct{}
}

func (e renewalHoldingEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.calls.Add(1)
	select {
	case e.started <- struct{}{}:
	default:
	}
	select {
	case <-e.release:
		return gate.StageOutput{Data: "completed"}, nil
	case <-ctx.Done():
		return gate.StageOutput{}, ctx.Err()
	}
}

func TestTwoWorkersRollingLeaseRunsExactlyOnce(t *testing.T) {
	t.Parallel()
	store, root := newEscalateCrashStore(t)
	first := newEscalateCrashBackend(t, store, root)
	second := newEscalateCrashBackend(t, store, root)
	proj, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "renewal"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := first.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: proj.ID, Title: "long execution", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	clock := &renewalClock{now: time.Now().UTC()}
	initial := clock.read()
	if err = first.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: root, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	var grants, calls atomic.Int32
	grantEvents := make(chan struct{}, 8)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	a := &renewalLoopBridge{first, clock, &grants, make(chan time.Time, 16), make(chan time.Time, 16), nil}
	b := &renewalLoopBridge{second, clock, &grants, make(chan time.Time, 16), make(chan time.Time, 16), nil}
	a.granted, b.granted = grantEvents, grantEvents
	factory := func(string) (executor.RuntimeEngine, error) {
		return renewalHoldingEngine{&calls, started, release}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 2)
	run := func(backend *renewalLoopBridge, id string) {
		loop := worker.NewWorkerLoop(backend, backend, backend, factory, renewalWorkspace{root}, renewalPassingGates{}, worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: id, Labels: map[string]string{worker.ProjectRootLabel: root}}, 1, 10*time.Millisecond, 10*time.Millisecond)
		go func() { done <- loop.Run(ctx) }()
	}
	run(a, "first")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("renewal holder did not execute")
	}
	select {
	case <-grantEvents:
	default:
		t.Fatal("initial grant did not publish barrier")
	}
	run(b, "second")
	for _, elapsed := range []time.Duration{4 * time.Second, 8 * time.Second} {
		clock.advance(4 * time.Second)
		timeout := time.After(5 * time.Second)
		for {
			select {
			case at := <-a.renewed:
				if !at.Before(initial.Add(elapsed)) {
					goto renewed
				}
			case <-grantEvents:
				t.Fatal("active holder received a second queue grant")
			case <-timeout:
				t.Fatal("rolling renewal did not acknowledge current provider clock")
			}
		}
	renewed:
		for {
			select {
			case at := <-b.polled:
				if !at.Before(initial.Add(elapsed)) {
					goto observed
				}
			case <-grantEvents:
				t.Fatal("active holder received a second queue grant")
			case <-timeout:
				t.Fatal("competitor did not poll renewed grant")
			}
		}
	observed:
		if grants.Load() != 1 || calls.Load() != 1 {
			t.Fatalf("second queue grant or execution: grants=%d executions=%d", grants.Load(), calls.Load())
		}
	}
	close(release)
	// The accepted terminal report is visible before shutdown; polling is the
	// next loop iteration after its permit returns, providing a channel barrier.
	timeout := time.After(5 * time.Second)
	for {
		select {
		case <-a.polled:
			task, err = store.GetTask(t.Context(), task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if task.Status == model.TaskStatusCompleted {
				goto complete
			}
		case <-timeout:
			t.Fatal("single execution did not complete")
		}
	}
complete:
	cancel()
	for range 2 {
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if grants.Load() != 1 || calls.Load() != 1 {
		t.Fatalf("second queue grant or execution: grants=%d executions=%d", grants.Load(), calls.Load())
	}
}

func TestCrashedHolderExpiresAndIssuesNextGeneration(t *testing.T) {
	t.Parallel()
	testEffectExpiryVariants(t, testCrashedHolderExpiresAndIssuesNextGeneration)
}

func testCrashedHolderExpiresAndIssuesNextGeneration(t *testing.T, nonManaged bool) {
	store, root := newEscalateCrashStore(t)
	clock := &renewalClock{now: time.Now().UTC()}
	first := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "crashed", root, []string{"codex", "engine"})
	next := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "next", root, []string{"codex", "engine"})
	if nonManaged {
		// Project-root is the non-managed kind an expired grant re-leases;
		// an expired tmpdir grant is held for its retained allocation.
		first.ConfigureExternalEffectWorkspaceKind(public.ExternalEffectWorkspaceProject)
	}
	for _, l := range []*sqlite.SQLiteTaskLeaser{first, next} {
		if err := l.ConfigureLeaseClock(time.Second, clock.read); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "crashed-task", ProjectRoot: root, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := first.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	successor, err := next.LeaseTask(t.Context())
	if !nonManaged {
		if successor != nil || !errors.Is(err, sqlite.ErrQueueEmpty) {
			t.Fatalf("unclassified acquisition eligible after expiry: %v", err)
		}
		assertEffectHoldReason(t, store, grant.LeaseToken, "runtime_origin_unverified")
		return
	}
	if err != nil {
		t.Fatal("crashed holder did not become re-leasable:", err)
	}
	if successor.RowID != grant.RowID || successor.LeaseGeneration != "2" || successor.LeaseToken != grant.RowID {
		t.Fatalf("wrong next grant/generation: %+v", successor)
	}
	if _, err = first.RenewLease(t.Context(), executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}); err == nil {
		t.Fatal("crashed generation renewed successor")
	}
}

type renewalPassingGates struct{}

func (renewalPassingGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	res := &gate.RunResult{Accepted: true}
	return res, nil
}

// ResolveRunBinding exercises the same read-only saved-grant operation as the host adapter.
func (b *renewalLoopBridge) ResolveRunBinding(ctx context.Context, binding executor.LeaseBinding) (executor.RunBinding, error) {
	native, originErr := procidentity.ProcessHostIdentity(ctx)
	if originErr != nil {
		return executor.RunBinding{}, originErr
	}
	raw, err := json.Marshal(daemonproto.WorkerResolveRunBindingParams{ProcessDrainVersion: 1, ProcessHost: native, RunContractVersion: 1, ExecutionID: binding.ExecutionID, Lease: binding.Lease})
	if err != nil {
		return executor.RunBinding{}, err
	}
	out, err := b.b.handleResolveRunBinding(ctx, raw)
	if err != nil {
		return executor.RunBinding{}, err
	}
	result, err := daemonproto.DecodeWorkerResolveRunBindingResult(out, binding.Lease)
	return result.Run, err
}
