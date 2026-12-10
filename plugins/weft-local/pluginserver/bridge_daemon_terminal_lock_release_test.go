package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type terminalLockFixture struct {
	declared      bool
	maxParallel   int
	processHost   *public.ProcessHostIdentity
	workspaceKind string
	t             *testing.T
	store         *sqlite.SQLiteStore
	root, taskID  string
	b             *daemonWorkerBackend
	audit         *executionMutationAudit
	reads         *Registry
	lease         public.WorkerLeaseResult
	payload       json.RawMessage
}

func newTerminalLockFixture(t *testing.T, audit *executionMutationAudit, declared ...bool) *terminalLockFixture {
	return newTerminalLockFixtureWithKind(t, audit, "", declared...)
}

func newTerminalLockFixtureWithKind(t *testing.T, audit *executionMutationAudit, kind string, declared ...bool) *terminalLockFixture {
	return newTerminalLockFixtureWithCapacity(t, audit, kind, 2, nil, declared...)
}

func newTerminalLockFixtureWithCapacity(t *testing.T, audit *executionMutationAudit, kind string, maxParallel int, processHost *public.ProcessHostIdentity, declared ...bool) *terminalLockFixture {
	t.Helper()
	if !audit.requireRegistered(t) {
		return nil
	}
	store, root := newEscalateCrashStore(t)
	f := &terminalLockFixture{t: t, store: store, root: root, declared: true, maxParallel: maxParallel, processHost: processHost, workspaceKind: kind, audit: audit}
	if len(declared) != 0 {
		f.declared = declared[0]
	}
	f.b = f.backend("worker")
	proj, err := service.NewProjectService(store).Create(context.Background(), model.CreateProject{Name: "terminal lock"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.b.snapshotBinding().taskSvc.Create(context.Background(), model.CreateTask{ProjectID: proj.ID, Title: "terminal transaction", Status: string(model.TaskStatusTodo)})
	if err != nil {
		t.Fatal(err)
	}
	f.taskID = task.ID
	f.payload, err = queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: json.RawMessage(`{"prompt":"probe"}`), RequiredEngine: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	f.reads = NewRegistry()
	RegisterPluginHandlers(f.reads, plugin)
	if _, err := RegisterDaemonDispatchMCPHandlers(f.reads, plugin); err != nil {
		t.Fatal(err)
	}
	f.lease = f.acquire(f.b)
	t.Cleanup(func() { assertExecutionMutationGatesEmpty(t, f.audit) })
	return f
}
func (f *terminalLockFixture) backend(id string) *daemonWorkerBackend {
	f.t.Helper()
	if !f.audit.requireRegistered(f.t) {
		return nil
	}
	b := f.audit.track(f.t, newEscalateCrashBackend(f.t, f.store, f.root, f.declared))
	if f.processHost != nil {
		b.captureProcessHost = func(context.Context) (public.ProcessHostIdentity, error) { return *f.processHost, nil }
	}
	labels := map[string]string{worker.ProjectRootLabel: f.root}
	if f.workspaceKind != "" {
		labels[public.ExternalEffectWorkspaceKindLabel] = f.workspaceKind
		if f.workspaceKind == public.ExternalEffectWorkspaceTmpdir {
			labels[public.ExternalEffectRuntimeLocatorLabel] = testTmpdirAllocationRoot()
		}
	}
	redispatchRaceMustCall(f.t, b.handleRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: id, Engines: []string{"codex"}, MaxParallel: f.maxParallel, Labels: labels}})
	return b
}
func (f *terminalLockFixture) acquire(b *daemonWorkerBackend) public.WorkerLeaseResult {
	f.t.Helper()
	if err := b.ownerLeaser().Enqueue(context.Background(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: f.taskID, RawPayload: f.payload}); err != nil {
		f.t.Fatal(err)
	}
	var l public.WorkerLeaseResult
	var host public.ProcessHostIdentity
	if f.processHost != nil {
		host = *f.processHost
	} else {
		host = processRecoveryFixtureHost(f.t)
	}
	if err := json.Unmarshal(redispatchRaceMustCall(f.t, b.handleLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: host, RunContractVersion: daemonproto.RunContractVersion}), &l); err != nil {
		f.t.Fatal(err)
	}
	if l.TaskID != f.taskID || l.ExecutionID == "" {
		f.t.Fatalf("missing acquisition: %+v", l)
	}
	return l
}
func (f *terminalLockFixture) lockParams(l public.WorkerLeaseResult, id string) daemonproto.LockParams {
	return daemonproto.LockParams{WorkerExecutionBinding: redispatchRaceBinding(l), TaskID: f.taskID, LockerID: id}
}
func (f *terminalLockFixture) lock() {
	redispatchRaceMustCall(f.t, f.b.handleExecutionLock, f.lockParams(f.lease, "worker"))
	redispatchRaceMustCall(f.t, f.b.handleAck, daemonproto.LeaseTokenParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken})
}
func (f *terminalLockFixture) read(method string) json.RawMessage {
	f.t.Helper()
	p := map[string]any{"task_id": f.taskID}
	if method == "list_queue" {
		p["all_projects"] = true
	}
	raw, err := f.reads.HandleRequest(context.Background(), method, "tasks", method, redispatchRaceJSON(f.t, p))
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}
func (f *terminalLockFixture) task() model.Task {
	f.t.Helper()
	var task model.Task
	if err := json.Unmarshal(f.read("get"), &task); err != nil {
		f.t.Fatal(err)
	}
	return task
}
func (f *terminalLockFixture) report(ctx context.Context, kind string) error {
	binding := redispatchRaceBinding(f.lease)
	// AC 9: these direct-handler fixtures launch no engine. Pin actual
	// not-started proof, rather than assuming an absent field retires capacity.
	drain := &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "terminal-fixture", NotStarted: true, DrainKnown: true}}}
	var err error
	switch kind {
	case "complete":
		_, err = f.b.handleComplete(ctx, redispatchRaceJSON(f.t, public.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: f.lease.LeaseToken, Result: executor.RunResult{Success: true}}))
	case "fail":
		_, err = f.b.handleFail(ctx, redispatchRaceJSON(f.t, public.WorkerFailParams{WorkerExecutionBinding: binding, LeaseToken: f.lease.LeaseToken, Reason: "probe failure", ProcessDrain: drain}))
	case "escalate":
		_, err = f.b.handleEscalate(ctx, redispatchRaceJSON(f.t, public.WorkerEscalateParams{WorkerExecutionBinding: binding, LeaseToken: f.lease.LeaseToken, Event: executor.EscalationEvent{TaskID: f.taskID, Reason: executor.EscalationReasonHumanReviewRequest, Question: "choose"}, ProcessDrain: drain}))
	default:
		f.t.Fatalf("unknown report %q", kind)
	}
	return err
}
func (f *terminalLockFixture) capture() workerExecution {
	f.b.mu.Lock()
	defer f.b.mu.Unlock()
	return f.b.executions[f.lease.ExecutionID]
}
func (f *terminalLockFixture) reopen() {
	if _, err := service.NewTaskService(service.DepsFromFullStore(f.store)).TransitionTask(f.t.Context(), f.taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "legacy worker fixture retry", Force: true, ClaimedBy: daemonproto.RedispatchClaimant}); err != nil {
		f.t.Fatal(err)
	}
}
func assertExecutionMutationGatesEmpty(t executionMutationReporter, audit *executionMutationAudit) {
	t.Helper()
	if entries := audit.snapshot(t); len(entries) != 0 {
		t.Errorf("mutation gate entries leaked: %d", len(entries))
	}
}
func (f *terminalLockFixture) enterCheckedWork() {
	f.t.Helper()
	redispatchRaceMustCall(f.t, f.b.handleWorkflowState, daemonproto.BoundWorkerWorkflowStateParams{
		WorkerExecutionBinding:    redispatchRaceBinding(f.lease),
		WorkerWorkflowStateParams: public.WorkerWorkflowStateParams{LeaseToken: f.lease.LeaseToken, From: "claimed", State: "in_progress"},
	})
}

func TestDaemonWorker_CompletionRequiresCheckedWork(t *testing.T) {
	f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
	f.lock()
	removeDispatchEntryEvidence(t, f.store, f.taskID)
	before := f.task()
	err := f.report(t.Context(), "complete")
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || refusal.ErrorKind() != "release_check_required" {
		t.Fatalf("worker completion: %v", err)
	}
	after := f.task()
	if after.Status != before.Status || after.LockedBy != before.LockedBy || !after.UpdatedAt.Equal(before.UpdatedAt) || f.capture().settled {
		t.Fatalf("refused worker report changed task or settlement: %+v / %+v", after, f.capture())
	}
	f.enterCheckedWork()
	if err := f.report(t.Context(), "complete"); err != nil {
		t.Fatal(err)
	}
	if after := f.task(); after.Status != model.TaskStatusCompleted || after.LockedBy != "" {
		t.Fatalf("checked completion: %+v", after)
	}
}

func TestDaemonWorker_TerminalCommitReleasesOwnedLock(t *testing.T) {
	// AC 9 legacy control: this matrix includes historical continuation or
	// generation regrant, which a declared unknown hold does not authorize.

	for _, kind := range []string{"complete", "fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
			f.lock()
			if kind == "complete" {
				f.enterCheckedWork()
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := f.report(ctx, kind); err != nil {
				t.Fatal(err)
			}
			task := f.task()
			want := map[string]model.TaskStatus{"complete": model.TaskStatusCompleted, "fail": model.TaskStatusBlocked, "escalate": model.TaskStatusEscalated}[kind]
			if task.LockedBy != "" || task.Status != want || f.capture().lockHeld {
				t.Fatalf("terminal commit retained lock: task=%+v capture=%+v", task, f.capture())
			}
			raw := f.read("list_queue")
			var page struct {
				Items []map[string]any `json:"items"`
			}
			_ = json.Unmarshal(raw, &page)
			if len(page.Items) != 1 || page.Items[0]["state"] != "terminal" || page.Items[0]["leased_at"] == nil || page.Items[0]["lease_holder"] != "worker" || page.Items[0]["terminal_at"] == nil {
				t.Fatalf("terminal queue receipt missing: %s", raw)
			}
			if err := f.report(context.Background(), kind); err != nil {
				t.Fatalf("duplicate: %v", err)
			}
		})
	}
}

// TestDaemonWorker_TerminalContinuationRefused proves the bridge refuses a
// second terminal report for one lease token instead of admitting the legacy
// Fail-then-Escalate continuation. Core accepts exactly one terminal report
// per lease (runner-contract R3/R4, KB 0fcfef68); only an older worker binary
// still sends the pair, and it must receive the typed refusal rather than a
// crash.
func TestDaemonWorker_TerminalContinuationRefused(t *testing.T) {
	f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
	f.lock()
	if err := f.report(context.Background(), "fail"); err != nil {
		t.Fatal(err)
	}
	before := f.task()
	afterFail := f.capture()
	queue := string(f.read("list_queue"))
	var refusal *transport.ProtocolError
	err := f.report(context.Background(), "escalate")
	if !errors.As(err, &refusal) || refusal.Code != public.CodeLeaseLost {
		t.Fatalf("escalate after fail refusal: %v", err)
	}
	after := f.task()
	if after.Status != model.TaskStatusBlocked || after.LockedBy != before.LockedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("refused continuation changed task: %+v", after)
	}
	if capture := f.capture(); capture.terminalKind != afterFail.terminalKind || capture.settled != afterFail.settled || capture.lockHeld != afterFail.lockHeld {
		t.Fatalf("refused continuation changed capture: %+v", capture)
	}
	if string(f.read("list_queue")) != queue {
		t.Fatalf("refused continuation changed queue")
	}
}

func TestDaemonWorker_TerminalReleasePreservesForeignAcquisition(t *testing.T) {
	t.Parallel()
	// AC 9 legacy control: this matrix includes historical continuation or
	// generation regrant, which a declared unknown hold does not authorize.

	t.Run("same_worker_different_execution", func(t *testing.T) {
		f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
		b := f.backend("worker")
		next := f.acquire(b)
		redispatchRaceMustCall(t, b.handleExecutionLock, f.lockParams(next, "worker"))
		if err := f.report(context.Background(), "fail"); err == nil {
			t.Fatal("terminal release cleared foreign acquisition lock")
		}
		if f.task().LockedBy != "worker" {
			t.Fatal("terminal release cleared another acquisition's lock (same worker, different execution)")
		}
		b.mu.Lock()
		held := b.executions[next.ExecutionID].lockHeld
		b.mu.Unlock()
		if !held {
			t.Fatal("successor capture lost lock")
		}
	})
	t.Run("different_worker_refused", func(t *testing.T) {
		f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
		b := f.backend("other")
		next := f.acquire(b)
		redispatchRaceMustCall(t, b.handleExecutionLock, f.lockParams(next, "other"))
		if err := f.report(context.Background(), "fail"); err == nil {
			t.Fatal("foreign terminal report accepted")
		}
		if f.task().LockedBy != "other" {
			t.Fatal("foreign acquisition lock cleared")
		}
	})
	for _, tc := range []struct {
		name, kind string
	}{
		{"same_row_new_generation", public.ExternalEffectWorkspaceManaged},
		// Non-managed re-grant: project-root, since an expired tmpdir grant is held.
		{"same_row_new_generation_non_managed", public.ExternalEffectWorkspaceProject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTerminalLockFixtureWithKind(t, newExecutionMutationAudit(), tc.kind, false)
			f.lock()
			redispatchRaceMustCall(t, f.b.handleExecutionUnlock, f.lockParams(f.lease, "worker"))
			clock := &renewalClock{now: time.Now().UTC()}
			if err := f.b.ownerLeaser().ConfigureLeaseClock(time.Minute, clock.read); err != nil {
				t.Fatal(err)
			}
			redispatchRaceMustCall(t, f.b.handleDecline, redispatchRaceBinding(f.lease))
			clock.advance(time.Second)
			if tc.kind == public.ExternalEffectWorkspaceManaged {
				_, err := f.b.leasePrepared(t.Context(), f.b.snapshotBinding(), daemonproto.RunContractVersion)
				bindingCharacterizationError(t, err, daemonproto.CodeNoTasks)
				assertEffectHoldReason(t, f.store, f.lease.LeaseToken, "runtime_locator_missing")
				return
			}
			var next public.WorkerLeaseResult
			_ = json.Unmarshal(redispatchRaceMustCall(t, f.b.handleLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion}), &next)
			if next.LeaseToken != f.lease.LeaseToken || next.LeaseGeneration == f.lease.LeaseGeneration {
				t.Fatal("missing generation transition")
			}
			redispatchRaceMustCall(t, f.b.handleExecutionLock, f.lockParams(next, "worker"))
			if err := f.report(context.Background(), "fail"); err == nil {
				t.Fatal("stale generation accepted")
			}
			if f.task().LockedBy != "worker" {
				t.Fatal("stale generation cleared successor lock")
			}
		})
	}
}
func TestDaemonWorker_TerminalRefusalPreservesLock(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate"} {
		for _, fault := range []string{"stale_generation", "owner_mismatch"} {
			t.Run(kind+"/"+fault, func(t *testing.T) {
				f := newTerminalLockFixture(t, newExecutionMutationAudit())
				f.lock()
				before := f.task()
				queue := string(f.read("list_queue"))
				if fault == "stale_generation" {
					f.lease.LeaseGeneration = "invalid-generation"
				} else {
					other := "foreign"
					_, err := f.store.ClaimTaskLifecycle(context.Background(), f.taskID, other, &before.UpdatedAt)
					if err != nil {
						t.Fatal(err)
					}
					before = f.task()
				}
				if err := f.report(context.Background(), kind); err == nil {
					t.Fatal("refused terminal report accepted")
				}
				after := f.task()
				if after.LockedBy != before.LockedBy || !f.capture().lockHeld || string(f.read("list_queue")) != queue {
					t.Fatalf("refusal changed lock or queue: %+v", after)
				}
			})
		}
	}
}

type terminalTransactionStore struct {
	storage.Store
	rollback bool
	after    func()
	before   func()
}

func (s *terminalTransactionStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	if s.before != nil {
		s.before()
	}
	err := s.Store.WithTx(ctx, func(tx storage.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		if s.rollback {
			return errors.New("injected terminal rollback")
		}
		return nil
	})
	if err == nil && s.after != nil {
		s.after()
	}
	return err
}
func TestDaemonWorker_TerminalRollbackPreservesLock(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			before := f.task()
			queue := string(f.read("list_queue"))
			f.b.store = &terminalTransactionStore{Store: f.store, rollback: true}
			if err := f.report(context.Background(), kind); err == nil {
				t.Fatal("rollback accepted")
			}
			if after := f.task(); after.LockedBy != before.LockedBy || after.Status != before.Status || !f.capture().lockHeld || string(f.read("list_queue")) != queue {
				t.Fatalf("rollback published release: %+v", after)
			}
		})
	}
}
func TestDaemonWorker_TerminalReleaseSurvivesDeliveryError(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	if err := os.MkdirAll(filepath.Join(f.root, ".weft", "daemon.db"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := f.report(context.Background(), "escalate"); err == nil {
		t.Fatal("delivery error not induced")
	}
	if f.task().LockedBy != "" || f.capture().lockHeld || f.capture().terminalKind != "escalate" {
		t.Fatal("committed release lost on delivery failure")
	}
	redispatchRaceMustCall(t, f.b.handleExecutionUnlock, f.lockParams(f.lease, "worker"))
}
func TestDaemonWorker_LateTerminalUnlockPreservesSuccessor(t *testing.T) {
	t.Parallel()
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	for _, id := range []string{"worker", "other"} {
		t.Run(id, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
			f.lock()
			if err := f.report(context.Background(), "escalate"); err != nil {
				t.Fatal(err)
			}
			f.reopen()
			b := f.backend(id)
			next := f.acquire(b)
			redispatchRaceMustCall(t, b.handleExecutionLock, f.lockParams(next, id))
			before := f.task()
			for i := 0; i < 2; i++ {
				redispatchRaceMustCall(t, f.b.handleExecutionUnlock, f.lockParams(f.lease, "worker"))
			}
			after := f.task()
			if after.LockedBy != id || after.ClaimedBy != before.ClaimedBy || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("late unlock cleared successor lock: %+v", after)
			}
			for _, fault := range []string{"execution", "generation", "task", "locker", "missing_binding"} {
				p := f.lockParams(f.lease, "worker")
				switch fault {
				case "execution":
					p.ExecutionID = "unknown"
				case "generation":
					p.Lease = &executor.LeaseRef{Token: p.Lease.Token, Generation: "wrong"}
				case "task":
					p.TaskID = "wrong"
				case "locker":
					p.LockerID = "wrong"
				case "missing_binding":
					p.WorkerExecutionBinding = public.WorkerExecutionBinding{}
				}
				if _, err := f.b.handleExecutionUnlock(context.Background(), redispatchRaceJSON(t, p)); err == nil {
					t.Fatalf("tampered %s unlock accepted", fault)
				}
			}
			if f.task().LockedBy != id {
				t.Fatal("tampered unlock cleared successor lock")
			}
		})
	}
	t.Run("legacy_empty_is_noop", func(t *testing.T) {
		f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
		before := f.task()
		redispatchRaceMustCall(t, (&taskLockBackend{store: f.store, taskSvc: f.b.snapshotBinding().taskSvc}).handleUnlock, daemonproto.LockParams{TaskID: f.taskID, LockerID: "worker"})
		if !f.task().UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatal("empty unlock wrote task")
		}
	})
}
func waitTerminalSignal(t *testing.T, c <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(5 * time.Second):
		t.Fatalf("barrier not reached: %s", name)
	}
}
func TestDaemonWorker_TerminalReleaseSerializesCapturePublication(t *testing.T) {
	t.Parallel()
	f, release, entered, unlockDone := beginUnpublishedTerminalUnlock(t)
	// B has a separate live grant; its lock is acquired after A's SQL unlock.
	b := f.backend("worker")
	next := f.acquire(b)
	redispatchRaceMustCall(t, b.handleExecutionLock, f.lockParams(next, "worker"))
	terminalDone := make(chan error, 1)
	go func() { terminalDone <- f.report(context.Background(), "fail") }()
	waitTerminalPublicationBoundary(t, f, entered, release)
	// Without the gate, wait for the stale-capture terminal transaction to finish
	// before allowing A's old unlock receipt to publish.
	select {
	case <-entered:
		if err := <-terminalDone; err == nil {
			close(release)
			t.Fatal("terminal release cleared successor lock after unpublished unlock")
		}
		terminalDone = nil
	default:
	}
	close(release)
	if err := <-unlockDone; err != nil {
		t.Fatal("terminal release cleared successor lock after unpublished unlock")
	}
	if terminalDone != nil {
		if err := <-terminalDone; err == nil {
			t.Fatal("terminal release cleared successor lock after unpublished unlock")
		}
	}
	if f.task().LockedBy != "worker" {
		t.Fatal("terminal release cleared successor lock after unpublished unlock")
	}
}
func TestDaemonWorker_TerminalReleasePublicationPreservesLeaseLoss(t *testing.T) {
	t.Parallel()
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
	f.lock()
	committed, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.b.store = &terminalTransactionStore{Store: f.store, after: func() {
		blocked := false
		once.Do(func() { close(committed); blocked = true })
		if blocked {
			<-release
		}
	}}
	done := make(chan error, 1)
	go func() { done <- f.report(context.Background(), "fail") }()
	waitTerminalSignal(t, committed, "terminal commit")
	// Loss runs independently of the mutation gate and must survive publication.
	redispatchRaceMustCall(t, f.b.handleLeaseLost, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.taskID, Lease: *redispatchRaceBinding(f.lease).Lease, Reason: executor.LeaseLossRenewalRefused}})
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	capture := f.capture()
	if capture.lost != executor.LeaseLossRenewalRefused || capture.lockHeld || capture.terminalKind != "fail" {
		t.Fatalf("post-commit loss or release overwritten: %+v", capture)
	}
	redispatchRaceMustCall(t, f.b.handleExecutionUnlock, f.lockParams(f.lease, "worker"))
}
func TestExecutionMutationGateCleanup(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	release, err := acquireExecutionMutation(context.Background(), f.b, f.capture().binding)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := acquireExecutionMutation(ctx, f.b, f.capture().binding); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter: %v", err)
	}
	release()
	assertExecutionMutationGatesEmpty(t, f.audit)
	if _, err := f.b.handleExecutionLock(context.Background(), redispatchRaceJSON(t, f.lockParams(f.lease, "foreign"))); err == nil {
		t.Fatal("error exit not exercised")
	}
	assertExecutionMutationGatesEmpty(t, f.audit)
	f.lock()
	assertExecutionMutationGatesEmpty(t, f.audit)
}

func TestDaemonWorker_TerminalAlreadyTerminalReleasesOwnedLock(t *testing.T) {
	t.Parallel()
	for _, status := range []model.TaskStatus{model.TaskStatusCompleted, model.TaskStatusCancelled} {
		for _, kind := range []string{"complete", "fail"} {
			t.Run(string(status)+"/"+kind, func(t *testing.T) {
				f := newTerminalLockFixture(t, newExecutionMutationAudit())
				f.lock()
				if _, err := f.b.snapshotBinding().taskSvc.TransitionTask(context.Background(), f.taskID, service.TaskTransitionCommand{Status: status, Reason: "external terminal transition", Force: true}); err != nil {
					t.Fatal(err)
				}
				if f.task().LockedBy != "worker" {
					t.Fatal("external terminal transition did not retain test lock")
				}
				if err := f.report(context.Background(), kind); err != nil {
					t.Fatal(err)
				}
				if f.task().LockedBy != "" || f.capture().lockHeld || f.task().Status != status {
					t.Fatal("already terminal branch retained lock or changed disposition")
				}
			})
		}
	}
}
func TestDaemonWorker_TerminalServiceRefusalPreservesLock(t *testing.T) {
	testTerminalRefusalPreservesLock(t, `CREATE TRIGGER refuse_task_terminal BEFORE UPDATE OF status ON tasks WHEN NEW.status IN ('completed','blocked','escalated') BEGIN SELECT RAISE(ABORT,'terminal service refused'); END`, "service refusal not reached", "service refusal released lock: %+v")
}

func TestDaemonWorker_TerminalReportErrorCommitPreservesLock(t *testing.T) {
	t.Parallel()
	for _, code := range []string{daemonproto.CodeReportRefused, daemonproto.CodeReportUnavailable} {
		t.Run(code, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			committed := false
			p := public.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken, Reason: "refused"}
			_, err := f.b.mutateExecution(context.Background(), redispatchRaceJSON(t, p), "fail", func(b *daemonWorkerBackend, ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
				if !sqlite.AfterCommit(b.store, func() { committed = true }) {
					t.Fatal("report error not in transaction")
				}
				return nil, workerProtocolError(code, "injected report disposition")
			})
			if err == nil || !committed {
				t.Fatal("report-error commit branch not exercised")
			}
			if f.task().LockedBy != "worker" || !f.capture().lockHeld {
				t.Fatal("refused report published terminal release receipt")
			}
			if !f.capture().settled || f.capture().terminalKind != "fail" {
				t.Fatal("historical refused-report settlement changed")
			}
			if err := f.report(context.Background(), "fail"); err == nil {
				t.Fatal("terminal receipt guard accepted a still-leased row")
			}
			if f.task().LockedBy != "worker" || !f.capture().lockHeld {
				t.Fatal("refused-report retry released lock")
			}

		})
	}
}
func TestDaemonWorker_TerminalQueueRefusalPreservesLock(t *testing.T) {
	testTerminalRefusalPreservesLock(t, `CREATE TRIGGER refuse_terminal_queue BEFORE UPDATE OF status ON task_queue WHEN NEW.status IN ('completed','failed') BEGIN SELECT RAISE(ABORT,'queue terminal refused'); END`, "queue refusal not reached", "queue refusal released lock: %+v")
}

func TestDaemonWorker_TerminalPrecommitLossPreservesLock(t *testing.T) {
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	before := f.task()
	queue := string(f.read("list_queue"))
	// Record the protocol loss after the handler's writes, before its authority
	// recheck. The session-close transaction cannot run inside the SQL writer.
	p := public.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), LeaseToken: f.lease.LeaseToken, Reason: "probe failure"}
	_, err := f.b.mutateExecution(context.Background(), redispatchRaceJSON(t, p), "fail", func(scoped *daemonWorkerBackend, ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		result, err := scoped.handleFail(ctx, raw)
		if err != nil {
			return result, err
		}
		f.b.mu.Lock()
		capture := f.b.executions[f.lease.ExecutionID]
		capture.lost = executor.LeaseLossRenewalRefused
		f.b.executions[f.lease.ExecutionID] = capture
		f.b.mu.Unlock()
		return result, nil
	})
	if err == nil {
		t.Fatal("precommit loss accepted")
	}
	if after := f.task(); after.LockedBy != before.LockedBy || after.Status != before.Status || !f.capture().lockHeld || string(f.read("list_queue")) != queue {
		t.Fatalf("precommit loss published release: %+v", after)
	}
}

func TestDaemonWorker_UnboundLateUnlockCannotClearSuccessor(t *testing.T) {
	t.Parallel()
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
	f.lock()
	if err := f.report(context.Background(), "escalate"); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	nextBackend := f.backend("worker")
	next := f.acquire(nextBackend)
	redispatchRaceMustCall(t, nextBackend.handleExecutionLock, f.lockParams(next, "worker"))
	before := f.task()
	_, err := f.b.handleExecutionUnlock(context.Background(), redispatchRaceJSON(t, daemonproto.LockParams{TaskID: f.taskID, LockerID: "worker"}))
	after := f.task()
	if after.LockedBy != "worker" {
		t.Fatal("unbound late unlock cleared successor lock")
	}
	if err == nil {
		t.Fatal("unbound late unlock was accepted")
	}
	if !after.UpdatedAt.Equal(before.UpdatedAt) || after.ClaimedBy != before.ClaimedBy {
		t.Fatal("unbound late unlock wrote successor task")
	}
}

func testTerminalRefusalPreservesLock(t *testing.T, trigger, notReached, releasedLock string) {
	t.Helper()
	for _, kind := range []string{"complete", "fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			before := f.task()
			queue := string(f.read("list_queue"))
			if _, err := f.store.DB().Exec(trigger); err != nil {
				t.Fatal(err)
			}
			if err := f.report(context.Background(), kind); err == nil {
				t.Fatal(notReached)
			}
			if after := f.task(); after.LockedBy != before.LockedBy || after.Status != before.Status || !f.capture().lockHeld || string(f.read("list_queue")) != queue {
				t.Fatalf(releasedLock, after)
			}
		})
	}
}

func beginUnpublishedTerminalUnlock(t *testing.T) (*terminalLockFixture, chan struct{}, chan struct{}, chan error) {
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	committed, release, entered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	calls := 0
	f.b.store = &terminalTransactionStore{Store: f.store, before: func() {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 2 {
			close(entered)
		}
	}, after: func() {
		mu.Lock()
		n := calls
		mu.Unlock()
		if n == 1 {
			close(committed)
			<-release
		}
	}}
	unlockDone := make(chan error, 1)
	go func() {
		_, err := f.b.handleExecutionUnlock(context.Background(), redispatchRaceJSON(t, f.lockParams(f.lease, "worker")))
		unlockDone <- err
	}()
	waitTerminalSignal(t, committed, "unlock committed before capture publication")
	return f, release, entered, unlockDone
}
func waitTerminalPublicationBoundary(t *testing.T, f *terminalLockFixture, entered <-chan struct{}, release chan struct{}) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		executionMutations.Lock()
		g := executionMutations.entries[executionMutationKey{f.b, f.capture().binding.Canonical()}]
		waiting := g != nil && g.refs == 2
		executionMutations.Unlock()
		select {
		case <-entered:
			waiting = true
		default:
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("terminal request did not reach publication boundary")
		}
		runtime.Gosched()
	}
}
