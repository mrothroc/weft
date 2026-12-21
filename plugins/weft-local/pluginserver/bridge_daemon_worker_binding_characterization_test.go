package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/taskevents"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// This fixture dispatches the real backend methods through a registry while
// retaining the backend for component and execution-capture observations.
// It does not model the stdio framing, which belongs to transport.
type bindingCharacterizationFixture struct {
	b            *daemonWorkerBackend
	store        *sqlite.SQLiteStore
	registry     *Registry
	rootA, rootB string
}

func newBindingCharacterizationFixture(t *testing.T) *bindingCharacterizationFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	rootA, rootB, storeDir := t.TempDir(), t.TempDir(), t.TempDir()
	store, err := sqlite.New(filepath.Join(storeDir, "binding.db"), rootA, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(rootA))
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	b, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	// AC 9: preserve this original undeclared binding/retirement conformance
	// matrix; declared holds have separate production-provider tests.
	b.processDrainDeclared = false
	t.Cleanup(func() {
		b.snapshotBinding().escalation.mu.Lock()
		defer b.snapshotBinding().escalation.mu.Unlock()
		if b.snapshotBinding().escalation.store != nil {
			_ = b.snapshotBinding().escalation.store.Close()
		}
	})
	r := NewRegistry()
	for _, method := range []daemonMethod{
		{hostproto.MethodWorkerRegister, b.handleRegister},
		{daemonproto.MethodWorkerLease, b.handleLease},
		{hostproto.MethodWorkerAck, b.handleAck},
		{hostproto.MethodWorkerProgress, b.handleProgress},
		{daemonproto.MethodWorkerComplete, b.handleComplete},
		{daemonproto.MethodWorkerFail, b.handleFail},
	} {
		r.Register(hostproto.ComponentDaemon, method.method, method.handler)
	}
	return &bindingCharacterizationFixture{b: b, store: store, registry: r, rootA: rootA, rootB: rootB}
}

func (f *bindingCharacterizationFixture) call(t *testing.T, method string, params any) (json.RawMessage, error) {
	t.Helper()
	var raw json.RawMessage
	if params != nil {
		var err error
		raw, err = json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
	}
	return f.registry.HandleRequest(context.Background(), "binding-characterization", hostproto.ComponentDaemon, method, raw)
}

func (f *bindingCharacterizationFixture) must(t *testing.T, method string, params any) json.RawMessage {
	t.Helper()
	raw, err := f.call(t, method, params)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return raw
}

func (f *bindingCharacterizationFixture) register(t *testing.T, id, root string, preAck ...bool) {
	t.Helper()
	params := bindingRegisterParams(id, root)
	if len(preAck) > 0 && preAck[0] {
		params.Identity.Labels[daemonproto.WorkerAdmissionContractLabel] = daemonproto.WorkerAdmissionBoundLockAck
	}
	raw := f.must(t, hostproto.MethodWorkerRegister, params)
	var reg coreworker.RegisterResponse
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	if !reg.Accepted || reg.WorkerID != id {
		t.Fatalf("register=%+v", reg)
	}
	if !f.b.isRegistered() || f.b.ownerID() != id || f.b.snapshotBinding().acquisitionRoot != root {
		t.Fatalf("registered=%v owner=%q root=%q", f.b.isRegistered(), f.b.ownerID(), f.b.snapshotBinding().acquisitionRoot)
	}
}

func (f *bindingCharacterizationFixture) seed(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	project, err := service.NewProjectService(f.store).Create(ctx, model.CreateProject{Name: "binding project"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.b.ownerTaskSvc().Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "binding task", Status: string(model.TaskStatusTodo)})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: json.RawMessage(`{"prompt":"binding work"}`), RequiredEngine: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RawPayload: payload, ProjectRoot: f.b.snapshotBinding().acquisitionRoot}); err != nil {
		t.Fatal(err)
	}
	return task.ID
}

func (f *bindingCharacterizationFixture) acquire(t *testing.T) daemonproto.WorkerLeaseResult {
	t.Helper()
	taskID := f.seed(t)
	var lease daemonproto.WorkerLeaseResult
	if err := json.Unmarshal(f.must(t, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion}), &lease); err != nil {
		t.Fatal(err)
	}
	if lease.TaskID != taskID || lease.LeaseToken == "" || lease.ExecutionID == "" || lease.LeaseGeneration == "" {
		t.Fatalf("lease=%+v", lease)
	}
	capture, ok := f.b.executions[lease.ExecutionID]
	if !ok || capture.workerID != f.b.ownerID() || capture.root != f.b.snapshotBinding().acquisitionRoot {
		t.Fatalf("capture=%+v known=%v", capture, ok)
	}
	f.liveGrant(t, lease.TaskID)
	return lease
}

func characterizationBinding(lease daemonproto.WorkerLeaseResult) daemonproto.WorkerExecutionBinding {
	return daemonproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
}

func (f *bindingCharacterizationFixture) ack(t *testing.T, lease daemonproto.WorkerLeaseResult) {
	t.Helper()
	f.must(t, hostproto.MethodWorkerAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken})
	task, err := f.store.GetTask(context.Background(), lease.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.ClaimedBy != f.b.ownerID() {
		t.Fatalf("claim=%q owner=%q", task.ClaimedBy, f.b.ownerID())
	}
}

func (f *bindingCharacterizationFixture) fail(t *testing.T, lease daemonproto.WorkerLeaseResult) {
	t.Helper()
	f.must(t, daemonproto.MethodWorkerFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Reason: "characterization terminal"})
	assertEscalateCrashQueueStatus(t, f.store, lease.TaskID, "failed")
	capture := f.b.executions[lease.ExecutionID]
	if !capture.settled || capture.terminalKind != "fail" {
		t.Fatalf("terminal capture=%+v", capture)
	}
}

// queueGrantExpired reports whether a stored lease expiry has passed at
// instant. The value is a task_queue DATETIME column: scanning it into a string
// makes the SQLite driver render a whole-millisecond value without its trailing
// zeros, so the stored text ends in 'Z', which sorts after every digit and '.'.
// Comparing parsed instants, never the text, is what makes a whole-millisecond
// expiry compare correctly against an instant inside its own millisecond.
func queueGrantExpired(storedExpiry string, instant time.Time) (bool, error) {
	expiry, err := timefmt.Parse(storedExpiry)
	if err != nil {
		return false, err
	}
	return !expiry.After(instant), nil
}

// releasedRedispatchGrantCheckFailed mirrors the assertion releasedRedispatchGrant
// makes: the declined grant must be leased and already expired.
func releasedRedispatchGrantCheckFailed(status, storedExpiry string, instant time.Time) (bool, error) {
	expired, err := queueGrantExpired(storedExpiry, instant)
	if err != nil {
		return false, err
	}
	return status != "leased" || !expired, nil
}

// liveGrantCheckFailed mirrors the assertion liveGrant makes: the grant must be
// leased and still live.
func liveGrantCheckFailed(status, storedExpiry string, instant time.Time) (bool, error) {
	expired, err := queueGrantExpired(storedExpiry, instant)
	if err != nil {
		return false, err
	}
	return status != "leased" || expired, nil
}

// grantCheckMessage prints the facts the two helpers assert on: the observed
// status, the stored expiry, and the comparison instant.
func grantCheckMessage(status, storedExpiry string, instant time.Time) string {
	return fmt.Sprintf("status=%q expiry=%q instant=%q", status, storedExpiry, timefmt.Format(instant.UTC()))
}

// TestQueueGrantExpiryComparison_WholeMillisecond pins the comparison the two
// characterization helpers make. A stored expiry on a whole millisecond is
// rendered by the SQLite DATETIME scan without trailing zeros ("...46.842Z"),
// whose trailing 'Z' sorts after the digits of an instant inside the same
// millisecond ("...46.842266000Z"). The comparison must compare instants: a
// text comparison reports the expired grant as live. The instant is fixed, so
// the test neither sleeps nor depends on the wall clock.
func TestQueueGrantExpiryComparison_WholeMillisecond(t *testing.T) {
	// What a bare `Scan(&expiry)` receives for the canonical stored value below.
	const driverRenderedExpiry = "2026-12-21T08:19:46.842Z"
	instant := time.Date(2026, 12, 21, 8, 19, 46, 842266000, time.UTC)

	t.Run("released_redispatch_grant_is_expired", func(t *testing.T) {
		failed, err := releasedRedispatchGrantCheckFailed("leased", driverRenderedExpiry, instant)
		if err != nil {
			t.Fatal(err)
		}
		if failed {
			t.Fatalf("released redispatch grant reported not expired: %s", grantCheckMessage("leased", driverRenderedExpiry, instant))
		}
	})
	t.Run("expired_grant_fails_the_live_check", func(t *testing.T) {
		failed, err := liveGrantCheckFailed("leased", driverRenderedExpiry, instant)
		if err != nil {
			t.Fatal(err)
		}
		if !failed {
			t.Fatalf("expired grant passed the live check: %s", grantCheckMessage("leased", driverRenderedExpiry, instant))
		}
	})
}

func (f *bindingCharacterizationFixture) liveGrant(t *testing.T, taskID string) {
	t.Helper()
	var status, expiry string
	if err := f.store.DB().QueryRow(`SELECT status, lease_expires_at FROM task_queue WHERE task_id=?`, taskID).Scan(&status, &expiry); err != nil {
		t.Fatal(err)
	}
	instant := time.Now().UTC()
	failed, err := liveGrantCheckFailed(status, expiry, instant)
	if err != nil {
		t.Fatalf("grant %s: %v", grantCheckMessage(status, expiry, instant), err)
	}
	if failed {
		t.Fatalf("grant was not live: %s", grantCheckMessage(status, expiry, instant))
	}
}

func bindingCharacterizationError(t *testing.T, err error, code string) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Code != code {
		t.Fatalf("error=%v, want protocol code %s", err, code)
	}
}

func TestWorkerBindingCharacterization_Register(t *testing.T) {
	t.Run("first_without_lease", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		oldSvc := f.b.ownerTaskSvc()
		f.register(t, "worker-a", f.rootB)
		if f.b.snapshotBinding().root != f.rootB || f.b.snapshotBinding().escalation.root != f.rootB || f.b.ownerTaskSvc() == oldSvc {
			t.Fatal("registration did not rebind root-derived components")
		}
		lease := f.acquire(t)
		f.ack(t, lease)
		f.must(t, hostproto.MethodWorkerProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Percentage: 25, Message: "first registration"})
		var agent string
		if err := f.store.DB().QueryRow(`SELECT agent_name FROM work_logs WHERE task_id=? AND event_type='progress'`, lease.TaskID).Scan(&agent); err != nil {
			t.Fatal(err)
		}
		if agent != "worker-a" {
			t.Fatalf("reporter attribution=%q", agent)
		}
		subscriber, err := taskevents.NewSocketSubscriber(f.rootB)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = subscriber.Close() })
		subscriber.Subscribe(lease.TaskID)
		f.fail(t, lease)
		select {
		case event := <-subscriber.Events():
			if event.TaskID != lease.TaskID || event.Type != taskevents.TaskEventFailed {
				t.Fatalf("registered-root publisher event=%+v", event)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no terminal event at registered root")
		}
	})
	for _, name := range []string{"held_id_change", "held_root_change", "held_id_and_root_change", "held_root_to_empty", "held_empty_to_root", "held_placeholder_change", "same_identity_held"} {
		t.Run(name, func(t *testing.T) {
			f := newBindingCharacterizationFixture(t)
			oldID, oldRoot := "worker-a", f.rootA
			switch name {
			case "held_empty_to_root":
				oldRoot = ""
			case "held_placeholder_change":
				oldID, oldRoot = defaultPlaceholderWorkerID, ""
			}
			f.register(t, oldID, oldRoot)
			lease := f.acquire(t)
			oldSvc, oldLeaser, oldReporter := f.b.ownerTaskSvc(), f.b.ownerLeaser(), f.b.ownerReporter()
			before := f.b.executions[lease.ExecutionID]
			nextID, nextRoot := oldID, oldRoot
			switch name {
			case "held_id_change":
				nextID = "worker-b"
			case "held_root_change":
				nextRoot = f.rootB
			case "held_id_and_root_change", "held_placeholder_change":
				nextID, nextRoot = "worker-b", f.rootB
			case "held_root_to_empty":
				nextRoot = ""
			case "held_empty_to_root":
				nextRoot = f.rootB
			}
			oldBinding := f.b.snapshotBinding()
			if name == "same_identity_held" {
				f.register(t, nextID, nextRoot)
			} else {
				_, err := f.call(t, hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: nextID, Labels: map[string]string{coreworker.ProjectRootLabel: nextRoot}}})
				assertWorkerBindingError(t, err, "CONFLICT", workerBindingHeldErrorKind)
			}
			if f.b.snapshotBinding() != oldBinding || f.b.ownerTaskSvc() != oldSvc || f.b.ownerLeaser() != oldLeaser || f.b.ownerReporter() != oldReporter {
				t.Fatal("registration replaced a held binding or its components")
			}
			current := f.b.executions[lease.ExecutionID]
			if !current.binding.Equal(before.binding) || current.sessionID != before.sessionID || current.rowID != before.rowID || current.root != before.root || current.workerID != before.workerID || current.storageRef != before.storageRef || current.lost != before.lost || current.settled != before.settled || current.terminalKind != before.terminalKind || current.lockHeld != before.lockHeld || current.acknowledged != before.acknowledged || current.pendingMutations != before.pendingMutations {
				t.Fatal("registration rewrote old capture")
			}
			reason, err := oldLeaser.CheckLeaseRef(context.Background(), before.storageRef)
			if err != nil || reason != "" {
				t.Fatalf("old grant reason=%q err=%v", reason, err)
			}
			f.liveGrant(t, lease.TaskID)
		})
	}
	t.Run("after_release", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		f.register(t, "worker-a", f.rootA)
		lease := f.acquire(t)
		f.ack(t, lease)
		f.fail(t, lease)
		f.register(t, "worker-b", f.rootB)
	})
	t.Run("blank_identity", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		f.register(t, "worker-a", f.rootA)
		svc, leaser, reporter := f.b.ownerTaskSvc(), f.b.ownerLeaser(), f.b.ownerReporter()
		_, err := f.call(t, hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: " \t", Labels: map[string]string{coreworker.ProjectRootLabel: f.rootB}}})
		bindingCharacterizationError(t, err, daemonproto.CodeInvalidParams)
		if f.b.ownerID() != "worker-a" || f.b.snapshotBinding().acquisitionRoot != f.rootA || f.b.snapshotBinding().root != f.rootA || f.b.ownerTaskSvc() != svc || f.b.ownerLeaser() != leaser || f.b.ownerReporter() != reporter || !f.b.isRegistered() {
			t.Fatal("invalid registration changed owner state")
		}
	})
}

func TestWorkerBindingCharacterization_Rebind(t *testing.T) {
	t.Run("root_change_without_lease", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		writeBindingCharacterizationProcess(t, f.rootA, "phase_a")
		writeBindingCharacterizationProcess(t, f.rootB, "phase_b")
		f.register(t, "worker-a", f.rootA)
		taskID := f.seed(t)
		oldSvc := f.b.ownerTaskSvc()
		if _, err := oldSvc.Claim(context.Background(), taskID, "worker-a"); err != nil {
			t.Fatal(err)
		}
		if err := oldSvc.EnterWorkflowState(context.Background(), taskID, "worker-a", "claimed", "phase_a"); err != nil {
			t.Fatal(err)
		}
		f.register(t, "worker-b", f.rootB)
		if f.b.ownerTaskSvc() == oldSvc || f.b.snapshotBinding().root != f.rootB || f.b.snapshotBinding().root != f.rootB {
			t.Fatal("root service not rebuilt")
		}
		title := "old service write after rebind"
		if _, err := oldSvc.UpdateData(context.Background(), taskID, service.TaskDataUpdate{Fields: service.TaskDataFields{Title: &title}}); err != nil {
			t.Fatal(err)
		}
		task, err := f.b.ownerTaskSvc().Get(context.Background(), taskID)
		if err != nil || task.Title != title {
			t.Fatalf("shared store task=%+v err=%v", task, err)
		}
		second := f.seed(t)
		if _, err := f.b.ownerTaskSvc().Claim(context.Background(), second, "worker-b"); err != nil {
			t.Fatal(err)
		}
		if err := f.b.ownerTaskSvc().EnterWorkflowState(context.Background(), second, "worker-b", "claimed", "phase_b"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("empty_root_keeps_effective_root", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		f.register(t, "worker-a", f.rootB)
		svc := f.b.ownerTaskSvc()
		f.register(t, "worker-b", "")
		if f.b.snapshotBinding().root != f.rootB || f.b.ownerTaskSvc() != svc || f.b.snapshotBinding().escalation.root != f.rootB {
			t.Fatal("empty root erased effective root")
		}
	})
	t.Run("old_escalation_dependency_root", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		f.register(t, "worker-a", f.rootA)
		oldCreator := f.b.snapshotBinding().escalation
		if oldCreator.store != nil {
			t.Fatal("unexpected eager escalation store")
		}
		f.register(t, "worker-b", f.rootB)
		if f.b.snapshotBinding().escalation == oldCreator || oldCreator.root != f.rootA || f.b.snapshotBinding().escalation.root != f.rootB || oldCreator.store != nil {
			t.Fatal("old escalation dependency changed root or replacement was not lazy")
		}
	})
	t.Run("private_bind_with_held_lease", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		f.register(t, "worker-a", f.rootA)
		lease := f.acquire(t)
		oldLeaser := f.b.ownerLeaser()
		capture := f.b.executions[lease.ExecutionID]
		if err := f.b.bindOwner("worker-b", f.rootB, []string{"codex", "engine"}); err != nil {
			t.Fatal(err)
		}
		if f.b.ownerID() != "worker-b" || f.b.snapshotBinding().root != f.rootB || f.b.snapshotBinding().acquisitionRoot != f.rootB {
			t.Fatal("private fixture bind did not swap owner")
		}
		reason, err := oldLeaser.CheckLeaseRef(context.Background(), capture.storageRef)
		if err != nil || reason != "" {
			t.Fatalf("old live grant reason=%q err=%v", reason, err)
		}
		f.liveGrant(t, lease.TaskID)
	})
}

func writeBindingCharacterizationProcess(t *testing.T, root, phase string) {
	t.Helper()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	definition := `process:
  name: binding-fixture
  version: "1.0"
states:
  - name: todo
    claimable: true
    claim_target: claimed
  - name: claimed
  - name: ` + phase + `
  - name: finished
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: todo
transitions:
  - from: todo
    to: [claimed]
  - from: claimed
    to: [` + phase + `]
  - from: ` + phase + `
    to: [finished]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`
	if err := os.WriteFile(filepath.Join(dir, "process.yaml"), []byte(definition), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerBindingCharacterization_Report(t *testing.T) {
	for _, name := range []string{"held_id_change_then_report", "held_root_change_then_report", "same_identity_report", "terminal_redelivery"} {
		t.Run(name, func(t *testing.T) {
			f := newBindingCharacterizationFixture(t)
			f.register(t, "worker-a", f.rootA)
			lease := f.acquire(t)
			f.ack(t, lease)
			nextID, nextRoot := "worker-a", f.rootA
			switch name {
			case "held_id_change_then_report":
				nextID = "worker-b"
			case "held_root_change_then_report":
				nextRoot = f.rootB
			}
			if nextID != "worker-a" || nextRoot != f.rootA {
				old := f.b.snapshotBinding()
				_, err := f.call(t, hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: nextID, Labels: map[string]string{coreworker.ProjectRootLabel: nextRoot}}})
				assertWorkerBindingError(t, err, "CONFLICT", workerBindingHeldErrorKind)
				if f.b.snapshotBinding() != old {
					t.Fatal("held refusal changed report binding")
				}
			} else {
				f.register(t, nextID, nextRoot)
			}
			progress := hostproto.WorkerProgressParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Percentage: 30, Message: "binding progress"}
			terminal := daemonproto.WorkerFailParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken, Reason: "characterization terminal"}
			f.must(t, hostproto.MethodWorkerProgress, progress)
			f.fail(t, lease)
			if name == "terminal_redelivery" {
				f.must(t, daemonproto.MethodWorkerFail, terminal)
				_, err := f.call(t, daemonproto.MethodWorkerComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: characterizationBinding(lease), LeaseToken: lease.LeaseToken})
				bindingCharacterizationError(t, err, daemonproto.CodeLeaseLost)
			}
			var count int
			var agent string
			if err := f.store.DB().QueryRow(`SELECT COUNT(*), MIN(agent_name) FROM work_logs WHERE task_id=? AND event_type='progress' AND summary='30% complete: binding progress'`, lease.TaskID).Scan(&count, &agent); err != nil {
				t.Fatal(err)
			}
			if count != 1 || agent != "worker-a" {
				t.Fatalf("durable progress count=%d agent=%q", count, agent)
			}
			if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM task_status_log WHERE task_id=? AND reason='characterization terminal'`, lease.TaskID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("terminal status history=%d", count)
			}
		})
	}
	t.Run("captured_outbox_root", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		f.register(t, "worker-a", f.rootA)
		lease := f.acquire(t)
		f.ack(t, lease)
		reporter, evt, err := f.b.escalationReporter(lease.TaskID, outboxEvent())
		if err != nil {
			t.Fatal(err)
		}
		if err := f.b.bindOwner("worker-b", f.rootB, []string{"codex", "engine"}); err != nil {
			t.Fatal(err)
		}
		// Force delivery to remain pending, then replay after rebinding.
		blockedPath := filepath.Join(f.rootA, ".weft", "daemon.db")
		if err := os.MkdirAll(blockedPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := reporter.Escalate(context.Background(), lease.TaskID, evt); err == nil {
			t.Fatal("expected blocked escalation delivery")
		}
		rows, err := f.store.ListPendingEscalations(context.Background(), "", 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ProjectRoot != f.rootA || outboxCount(t, f.store, true) != 0 {
			t.Fatalf("pending=%+v consumed=%d", rows, outboxCount(t, f.store, true))
		}
		var root string
		if err := f.store.DB().QueryRow(`SELECT project_root FROM pending_escalations WHERE task_id=?`, lease.TaskID).Scan(&root); err != nil {
			t.Fatal(err)
		}
		if root != f.rootA {
			t.Fatalf("captured outbox root=%q", root)
		}
		if err := os.Remove(blockedPath); err != nil {
			t.Fatal(err)
		}
		if err := f.b.reconcileWorkerEscalations(); err != nil {
			t.Fatal(err)
		}
		if outboxCount(t, f.store, true) != 1 || outboxCount(t, f.store, false) != 0 {
			t.Fatal("replay did not consume the recorded intent exactly once")
		}
		if rows := readOutboxEscalations(t, f.rootA); len(rows) != 1 || rows[0].TaskID != lease.TaskID {
			t.Fatalf("root A escalations=%+v", rows)
		}
		if _, err := os.Stat(filepath.Join(f.rootB, ".weft", "daemon.db")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("root B daemon store: %v", err)
		}
	})
}

func TestWorkerBindingCharacterization_RejectedRedispatchGrant(t *testing.T) {
	t.Run("live_unissued_grant", func(t *testing.T) {
		f := newBindingCharacterizationFixture(t)
		taskID := f.seed(t)
		if _, err := f.b.ownerTaskSvc().TransitionTask(context.Background(), taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "redispatch fixture", Force: true, ClaimedBy: hostproto.RedispatchClaimant}); err != nil {
			t.Fatal(err)
		}
		_, err := f.call(t, daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})
		bindingCharacterizationError(t, err, hostproto.CodeNotRegistered)
		f.unissuedRedispatchGrant(t, taskID)
		if len(f.b.executions) != 0 || f.b.isRegistered() {
			t.Fatalf("captures=%d registered=%v", len(f.b.executions), f.b.isRegistered())
		}
		task, err := f.store.GetTask(context.Background(), taskID)
		if err != nil {
			t.Fatal(err)
		}
		if task.ClaimedBy != hostproto.RedispatchClaimant || task.Status != model.TaskStatusInProgress {
			t.Fatalf("reserved task=%+v", task)
		}
		var claims int
		if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM work_logs WHERE task_id=? AND event_type='claim' AND agent_name=?`, taskID, defaultPlaceholderWorkerID).Scan(&claims); err != nil {
			t.Fatal(err)
		}
		if claims != 0 {
			t.Fatalf("placeholder claim audit=%d", claims)
		}
		f.register(t, "worker-b", f.rootB)
		f.unissuedRedispatchGrant(t, taskID)
		var owner string
		if err := f.store.DB().QueryRow(`SELECT COALESCE(leased_by,'') FROM task_queue WHERE task_id=?`, taskID).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		if owner != "" {
			t.Fatalf("pre-grant refusal assigned owner=%q", owner)
		}
	})
}

func (f *bindingCharacterizationFixture) unissuedRedispatchGrant(t *testing.T, taskID string) {
	t.Helper()
	var status string
	var expiry sql.NullString
	var attempt, generation int64
	if err := f.store.DB().QueryRow(`SELECT status,lease_expires_at,run_attempt,lease_generation FROM task_queue WHERE task_id=?`, taskID).Scan(&status, &expiry, &attempt, &generation); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || expiry.Valid || attempt != 0 || generation != 0 {
		t.Fatalf("pre-grant refusal consumed authority: status=%s attempt=%d generation=%d", status, attempt, generation)
	}
}

func (f *bindingCharacterizationFixture) releasedRedispatchGrant(t *testing.T, taskID string) {
	t.Helper()
	var status, expiry string
	if err := f.store.DB().QueryRow(`SELECT status,lease_expires_at FROM task_queue WHERE task_id=?`, taskID).Scan(&status, &expiry); err != nil {
		t.Fatal(err)
	}
	instant := time.Now().UTC()
	failed, err := releasedRedispatchGrantCheckFailed(status, expiry, instant)
	if err != nil {
		t.Fatalf("grant %s: %v", grantCheckMessage(status, expiry, instant), err)
	}
	if failed {
		t.Fatalf("declined committed grant was not expired: %s", grantCheckMessage(status, expiry, instant))
	}
}
