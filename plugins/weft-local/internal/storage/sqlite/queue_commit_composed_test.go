//go:build unix

package sqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	wireproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type commitCodedFault struct{}

func (commitCodedFault) Error() string { return "commit storage fault" }
func (commitCodedFault) Code() int     { return 11 }

type commitAuthority struct {
	registry    *pluginserver.Registry
	attempts    atomic.Int32
	request     context.Context
	returned    chan struct{}
	err         error
	providerErr error
	ack         worker.LeaseRenewal
	// interleave, when set, pins the ordering CPU starvation produced on
	// loaded hosts: the completion lock commits while renewal attempt 2 is in
	// flight but before that attempt reaches its own COMMIT.
	interleave *lockRenewalInterleave
}

type lockRenewalInterleave struct {
	attemptStarted chan struct{}
	lockDone       chan struct{}
	lockOnce       sync.Once
}

func newLockRenewalInterleave() *lockRenewalInterleave {
	return &lockRenewalInterleave{attemptStarted: make(chan struct{}), lockDone: make(chan struct{})}
}

func (a *commitAuthority) call(ctx context.Context, method string, params any, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	result, err := a.registry.HandleRequest(ctx, "commit-cancel", daemonproto.ComponentDaemon, method, raw)
	err = cli.MapPluginWorkerError(ctx, err)
	if err == nil && out != nil {
		err = json.Unmarshal(result, out)
	}
	return err
}
func (a *commitAuthority) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	ordinal := a.attempts.Add(1)
	if ordinal == 2 {
		a.request = ctx
		if a.interleave != nil {
			close(a.interleave.attemptStarted)
			select {
			case <-a.interleave.lockDone:
			case <-ctx.Done():
			}
		}
	}
	var ack worker.LeaseRenewal
	err := a.call(ctx, wireproto.MethodWorkerRenew, wireproto.BindingFromContext(ctx), &ack)
	if ordinal == 2 {
		a.providerErr = err
	}
	err = wireproto.DecodeRenewalError(ctx, err)
	if ordinal == 2 {
		a.err, a.ack = err, ack
		close(a.returned)
	}
	return ack, err
}

type commitReporter struct {
	*commitAuthority
	lost    chan struct{}
	reports atomic.Int32
}

// Wait for the renewal result before acknowledging terminal state entry.
func (r *commitReporter) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	select {
	case <-r.returned:
	case <-ctx.Done():
		return ctx.Err()
	}
	if errors.Is(r.err, executor.ErrLeaseLost) {
		select {
		case <-r.lost:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.call(ctx, wireproto.MethodWorkerWorkflowState, daemonproto.BoundWorkerWorkflowStateParams{WorkerExecutionBinding: wireproto.BindingFromContext(ctx), WorkerWorkflowStateParams: wireproto.WorkerWorkflowStateParams{LeaseToken: token, From: from, State: state}}, nil)
}
func (r *commitReporter) AckTask(ctx context.Context, token string) error {
	return r.call(ctx, daemonproto.MethodWorkerAck, daemonproto.LeaseTokenParams{WorkerExecutionBinding: wireproto.BindingFromContext(ctx), LeaseToken: token}, nil)
}
func (r *commitReporter) Progress(ctx context.Context, token string, pct int, msg string) error {
	return r.call(ctx, daemonproto.MethodWorkerProgress, daemonproto.WorkerProgressParams{WorkerExecutionBinding: wireproto.BindingFromContext(ctx), LeaseToken: token, Percentage: pct, Message: msg}, nil)
}
func (r *commitReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	r.reports.Add(1)
	return r.call(ctx, wireproto.MethodWorkerComplete, wireproto.WorkerCompleteParams{WorkerExecutionBinding: wireproto.BindingFromContext(ctx), LeaseToken: token, Result: result}, nil)
}
func (r *commitReporter) Fail(ctx context.Context, token, reason string) error {
	r.reports.Add(1)
	return r.call(ctx, wireproto.MethodWorkerFail, wireproto.WorkerFailParams{WorkerExecutionBinding: wireproto.BindingFromContext(ctx), LeaseToken: token, Reason: reason}, nil)
}
func (r *commitReporter) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	r.reports.Add(1)
	return r.call(ctx, wireproto.MethodWorkerEscalate, wireproto.WorkerEscalateParams{WorkerExecutionBinding: wireproto.BindingFromContext(ctx), LeaseToken: token, Event: event}, nil)
}
func (r *commitReporter) LockTask(ctx context.Context, id, owner string) error {
	if i := r.interleave; i != nil {
		select {
		case <-i.attemptStarted:
		case <-ctx.Done():
			return ctx.Err()
		}
		defer i.lockOnce.Do(func() { close(i.lockDone) })
	}
	return r.call(ctx, daemonproto.MethodDaemonLock, daemonproto.LockParams{WorkerExecutionBinding: wireproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil)
}
func (r *commitReporter) UnlockTask(ctx context.Context, id, owner string) error {
	return r.call(ctx, daemonproto.MethodDaemonUnlock, daemonproto.LockParams{WorkerExecutionBinding: wireproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil)
}

type commitProvisioner struct {
	composedRenewalProvisioner
	ready chan struct{}
}

func (p *commitProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	select {
	case <-p.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return p.composedRenewalProvisioner.Provision(ctx, opts)
}

type commitUnusedEngine struct{}

func (commitUnusedEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, errors.New("terminal state entered engine")
}

func TestRunOnceRenewalCommitCancellation(t *testing.T) { testRunOnceCommit(t, "canceled_tx_done") }
func TestRunOnceRenewalCommitStorageLoss(t *testing.T) {
	for _, phase := range []string{"active", "settlement"} {
		t.Run(phase, func(t *testing.T) { testRunOnceCommit(t, phase) })
	}
}
func testRunOnceCommit(t *testing.T, scenario string) {
	root := t.TempDir()
	store, trace := sqlite.NewRenewalTraceStoreForTest(t, root)
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterDaemonWorkerHandlers(registry, plugin)
	authority := &commitAuthority{registry: registry, returned: make(chan struct{})}
	call := func(method string, params, out any) {
		t.Helper()
		if err := authority.call(t.Context(), method, params, out); err != nil {
			t.Fatal(err)
		}
	}
	call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: "holder", Engines: []string{"engine"}, Labels: map[string]string{worker.ProjectRootLabel: root}}}, nil)
	project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "commit cancellation"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := service.NewTaskService(service.DepsFromFullStore(store)).Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "one state", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "holder", root, []string{"engine"})
	if err := leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: root, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	var wire wireproto.WorkerLeaseResult
	call(wireproto.MethodWorkerLease, wireproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: nativeProcessRecoveryTestHost(t), RunContractVersion: daemonproto.RunContractVersion}, &wire)
	lease := wire.ToTaskLease()
	lease.Workflow = &executor.WorkflowSpec{ProcessYAML: "process: {name: one}\ninitial: in_progress\nstates:\n - {name: in_progress, terminal: true, terminal_kind: success}\n", StartState: "in_progress", TargetState: "in_progress"}
	ready, lost := make(chan struct{}), make(chan struct{})
	provisioner := &commitProvisioner{composedRenewalProvisioner: composedRenewalProvisioner{root: t.TempDir()}, ready: ready}
	reporter := &commitReporter{commitAuthority: authority, lost: lost}
	fault := commitCodedFault{}
	if scenario == "canceled_tx_done" {
		sqlite.SetRenewalCommitHookForTest(t, store.DB(), func(ctx context.Context) {
			if authority.attempts.Load() != 2 {
				return
			}
			close(ready)
			<-ctx.Done()
			// The sole connection returns only after the cancellation rollback.
			conn, err := store.DB().Conn(t.Context())
			if err != nil {
				panic(err)
			}
			if err = conn.Close(); err != nil {
				panic(err)
			}
		})
	} else {
		authority.interleave = newLockRenewalInterleave()
		// Arm on attempt 2's own pre-commit hook, never on the attempt ordinal
		// alone: other transactions (the completion lock) can commit while
		// attempt 2 is in flight. The store has one connection and the renewal
		// transaction holds it from the hook to its COMMIT, so the next traced
		// COMMIT after arming is that renewal's own.
		var armed atomic.Bool
		sqlite.SetRenewalCommitHookForTest(t, store.DB(), func(context.Context) {
			if authority.attempts.Load() == 2 {
				armed.Store(true)
			}
		})
		var readyOnce sync.Once
		trace.Reset(func(_ context.Context, query string) error {
			if sqlite.RenewalStatementKind(query) != "commit" || !armed.CompareAndSwap(true, false) {
				return nil
			}
			readyOnce.Do(func() { close(ready) })
			if scenario == "settlement" {
				<-authority.request.Done()
			}
			return fault
		})
	}
	var lossOnce sync.Once
	run := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: reporter, Provisioner: provisioner, EngineFactory: func(string) (executor.RuntimeEngine, error) { return commitUnusedEngine{}, nil }, Locker: reporter, LockerID: "holder", LossObserver: func(executor.LeaseLoss, string) { lossOnce.Do(func() { close(lost) }) }})
	// A mis-aimed injection must fail here, not hang the package: the bound is
	// far above a starved run's duration and cancels every gate the test holds.
	runCtx, cancelRun := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancelRun()
	observation, err := run.RunOnce(runCtx, worker.RunInput{Lease: lease, Authority: authority, RenewalCadence: 20 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
	select {
	case <-authority.returned:
	case <-runCtx.Done():
		t.Fatalf("renewal attempt 2 never returned: run err=%v", err)
	}
	if authority.ack.Lease.Token != "" {
		t.Fatal("failed renewal acknowledged authority")
	}
	if scenario == "canceled_tx_done" {
		var coded interface{ Code() int }
		t.Logf("sql.ErrTxDone=%t SQLite_code_present=%t context_canceled=%t", errors.Is(authority.providerErr, sql.ErrTxDone), errors.As(authority.providerErr, &coded), errors.Is(authority.providerErr, context.Canceled))
		if !errors.Is(authority.providerErr, sql.ErrTxDone) {
			t.Fatalf("wrong commit interleaving: %v", authority.err)
		}
		if err != nil {
			t.Fatalf("direct seam failed: %v", err)
		}
		if !observation.Terminal.Confirmed || reporter.reports.Load() != 1 {
			t.Fatalf("one confirmed terminal missing: %+v reports=%d", observation, reporter.reports.Load())
		}
	} else {
		var loss *executor.LeaseLostError
		var transient executor.RenewalTransientFacts
		if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalUnavailable || !errors.Is(authority.err, fault) || errors.Is(authority.providerErr, context.Canceled) || errors.As(authority.err, &transient) || reporter.reports.Load() != 0 || provisioner.cleaned.Load() {
			t.Fatalf("genuine commit loss did not fence execution: err=%v renewal=%v reports=%d cleaned=%t", err, authority.err, reporter.reports.Load(), provisioner.cleaned.Load())
		}
	}
}

func (*commitAuthority) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}
