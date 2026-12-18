package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestWorkerReleaseHoldRegisteredStrictIngress(t *testing.T) {
	t.Parallel()
	store, root := newEscalateCrashStore(t)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	RegisterDaemonWorkerHandlers(registry, p)
	_, err = registry.HandleRequest(context.Background(), "release-test", "daemon", public.MethodWorkerReleaseHold, json.RawMessage(`{"actor":"caller"}`))
	var protocol *transport.ProtocolError
	if err == nil || errors.As(err, &protocol) && protocol.ErrorKind() == public.ErrorKindMethodNotFound {
		t.Fatal("release method lacks strict ingress", err)
	}
	// Unlike a valid unsupported request this must fail at the typed boundary.
	if err != nil && err.Error() == "unknown method: daemon/worker_release_hold" {
		t.Fatal(err)
	}
}

func releaseHeldFixture(t *testing.T) *terminalLockFixture {
	t.Helper()
	return releaseHeldFixtureWithKind(t, "")
}

func releaseHeldFixtureWithKind(t *testing.T, kind string) *terminalLockFixture {
	t.Helper()
	f := newTerminalLockFixtureWithKind(t, newExecutionMutationAudit(), kind)
	f.lock()
	f.b.processDrainDeclared = true
	if _, err := f.store.DB().Exec(`UPDATE task_queue SET process_drain_hold_required=1`); err != nil {
		t.Fatal(err)
	}
	binding := redispatchRaceBinding(f.lease)
	_, err := f.b.handleLeaseLost(t.Context(), redispatchRaceJSON(t, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.taskID, Lease: *binding.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}, ProcessDrain: &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}))
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func heldReleaseParams(t *testing.T, f *terminalLockFixture) public.WorkerReleaseHoldParams {
	t.Helper()
	holds, err := f.store.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal("missing retained hold", err)
	}
	return public.WorkerReleaseHoldParams{HoldID: holds[0].ID, ExpectedHoldRevision: holds[0].Revision, OperationID: uuid.NewString(), Reason: "uid:999999"}
}
func TestWorkerReleaseHoldLocalActorComesFromProcessCredentials(t *testing.T) {
	t.Run("managed", func(t *testing.T) {
		testWorkerReleaseHoldLocalActor(t, public.ExternalEffectWorkspaceManaged)
	})
	t.Run("non_managed", func(t *testing.T) {
		testWorkerReleaseHoldLocalActor(t, public.ExternalEffectWorkspaceTmpdir)
	})
}

func testWorkerReleaseHoldLocalActor(t *testing.T, kind string) {
	t.Helper()
	f := releaseHeldFixtureWithKind(t, kind)
	p := heldReleaseParams(t, f)
	prior := processHoldReleaseEUID
	t.Cleanup(func() { processHoldReleaseEUID = prior })
	processHoldReleaseEUID = func() int { return 123 }
	raw, err := f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		t.Fatal(err)
	}
	r, err := public.DecodeWorkerReleaseHoldResult(raw)
	if err != nil {
		t.Fatal(err)
	}
	if r.Audit.Actor != "uid:123" || r.Audit.ActorSource != "local_os_project_owner" || r.Audit.QueueEffect != "requeued" {
		t.Fatalf("wrong actor/effect: actor=%s source=%s effect=%s", r.Audit.Actor, r.Audit.ActorSource, r.Audit.QueueEffect)
	}
	// Snapshot is retained state captured at release, never a fresh provider census.
	if r.Audit.Snapshot.ProcessDrain.State != "unknown" || r.Audit.Snapshot.FreshCensusState != "unavailable" {
		t.Fatal("override invented drain proof")
	}
	saved, err := f.store.GetProcessHold(t.Context(), p.HoldID)
	if err != nil || saved.MaterialState != "unknown" || saved.Release == nil {
		t.Fatal("audit/custody lost", err)
	}
	var queuedState, queuedGeneration string
	if err := f.store.DB().QueryRow(`SELECT status,lease_generation FROM task_queue WHERE task_id=?`, f.taskID).Scan(&queuedState, &queuedGeneration); err != nil || queuedState != "pending" || queuedGeneration == f.lease.LeaseGeneration {
		t.Fatal("release did not fence and requeue original row", err)
	}
	// Exact retry after backend reconstruction reads the immutable durable receipt.
	restarted := f.backend("worker")
	restarted.processDrainDeclared = true
	again, err := restarted.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		t.Fatal(err)
	}
	replay, err := public.DecodeWorkerReleaseHoldResult(again)
	if err != nil || !replay.Replayed || !reflect.DeepEqual(r.Audit, replay.Audit) {
		t.Fatal("receipt changed across restart", err)
	}
	// Use the isolated profile so the process workspace veto cannot account
	// for refusal of the managed successor.
	if err := restarted.ownerLeaser().ConfigureProcessWorkspaceProfile(public.ProcessDrainWorkspaceLeaseIsolated); err != nil {
		t.Fatal(err)
	}
	next, err := restarted.ownerLeaser().LeaseTask(t.Context())
	if kind == public.ExternalEffectWorkspaceManaged {
		if next != nil || !errors.Is(err, sqlite.ErrQueueEmpty) {
			t.Fatal("process hold release bypassed the external-effect fence", err)
		}
		assertEffectHoldReason(t, f.store, f.lease.LeaseToken, "runtime_locator_missing")
	} else {
		if err != nil {
			t.Fatal(err)
		}
		if next.TaskID != f.taskID || next.Run.Attempt != f.lease.Run.Attempt+1 {
			t.Fatal("not one retained successor")
		}
		if _, err = restarted.ownerLeaser().LeaseTask(t.Context()); !errors.Is(err, sqlite.ErrQueueEmpty) {
			t.Fatal("more than one successor", err)
		}
	}
	// Replay remains a read after the allocator has checked the released row.
	after, err := restarted.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		t.Fatal(err)
	}
	afterResult, err := public.DecodeWorkerReleaseHoldResult(after)
	if err != nil || !afterResult.Replayed || !reflect.DeepEqual(r.Audit, afterResult.Audit) {
		t.Fatal("allocation changed original receipt", err)
	}
	p.OperationID = uuid.NewString()
	_, err = restarted.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.ErrorKind() != public.ErrorKindProcessHoldConflict {
		t.Fatal("stale revision accepted after allocation", err)
	}
}
func TestWorkerReleaseHoldAuthorizationAndRollback(t *testing.T) {
	f := releaseHeldFixture(t)
	p := heldReleaseParams(t, f)
	old := processHoldReleaseEUID
	t.Cleanup(func() { processHoldReleaseEUID = old })
	processHoldReleaseEUID = func() int { return -1 }
	_, err := f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.ErrorKind() != public.ErrorKindProcessHoldOperatorRequired {
		t.Fatal("missing credentials accepted", err)
	}
	processHoldReleaseEUID = func() int { return 0 }
	t.Setenv("WEFT_WORKER_CREDENTIAL", "worker-token-canary")
	_, err = f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	if !errors.As(err, &protocol) || protocol.ErrorKind() != public.ErrorKindProcessHoldOperatorRequired {
		t.Fatal("worker credential accepted", err)
	}
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	// An audit persistence failure must roll back the lock, claim and queue edits.
	if _, err = f.store.DB().Exec(`CREATE TRIGGER refuse_release BEFORE UPDATE OF release_receipt_json ON worker_process_holds BEGIN SELECT RAISE(ABORT,'rollback-canary'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	if !errors.As(err, &protocol) || protocol.ErrorKind() != "process_hold_release_failed" {
		t.Fatal("rollback not safe", err)
	}
	hold, err := f.store.GetProcessHold(t.Context(), p.HoldID)
	if err != nil || hold.Revision != 1 || hold.CapacityState != "held" || hold.Release != nil {
		t.Fatal("partial audit release", err)
	}
	var status string
	var generation string
	if err = f.store.DB().QueryRow(`SELECT status,lease_generation FROM task_queue WHERE task_id=?`, f.taskID).Scan(&status, &generation); err != nil || status != "leased" || generation != f.lease.LeaseGeneration {
		t.Fatal("partial requeue", err)
	}
	task, err := f.store.GetTask(t.Context(), f.taskID)
	if err != nil || task.LockedBy != "worker" || task.ClaimedBy != "worker" {
		t.Fatal("partial lock/claim release", err)
	}
	if _, err = f.store.DB().Exec(`DROP TRIGGER refuse_release`); err != nil {
		t.Fatal(err)
	}
	raw, err := f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		t.Fatal(err)
	}
	result, err := public.DecodeWorkerReleaseHoldResult(raw)
	if err != nil || result.Audit.Actor != "uid:0" {
		t.Fatal("root process credential rejected", err)
	}

}

func TestWorkerReleaseHoldTerminalOutcomeNeverRequeued(t *testing.T) {
	for _, kind := range []string{"fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			f.b.processDrainDeclared = true
			if _, err := f.store.DB().Exec(`UPDATE task_queue SET process_drain_hold_required=1`); err != nil {
				t.Fatal(err)
			}
			d := &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}
			binding := redispatchRaceBinding(f.lease)
			var err error
			if kind == "fail" {
				_, err = f.b.handleFail(t.Context(), redispatchRaceJSON(t, public.WorkerFailParams{WorkerExecutionBinding: binding, LeaseToken: f.lease.LeaseToken, Reason: "EXECUTION_TIMEOUT", ProcessDrain: d}))
			} else {
				_, err = f.b.handleEscalate(t.Context(), redispatchRaceJSON(t, public.WorkerEscalateParams{WorkerExecutionBinding: binding, LeaseToken: f.lease.LeaseToken, Event: executor.EscalationEvent{TaskID: f.taskID, Reason: executor.EscalationReasonHumanReviewRequest, Question: "choose"}, ProcessDrain: d}))
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := f.store.GetTask(t.Context(), f.taskID)
			if err != nil {
				t.Fatal(err)
			}
			p := heldReleaseParams(t, f)
			raw, err := f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
			if err != nil {
				t.Fatal(err)
			}
			r, err := public.DecodeWorkerReleaseHoldResult(raw)
			if err != nil || r.Audit.QueueEffect != "not_runnable" {
				t.Fatal("terminal work reopened", err)
			}
			after, err := f.store.GetTask(t.Context(), f.taskID)
			if err != nil || after.Status != before.Status {
				t.Fatal("terminal outcome changed", err)
			}
			var status string
			if err = f.store.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id=?`, f.taskID).Scan(&status); err != nil || status != "failed" {
				t.Fatal("terminal row reopened", err)
			}
		})
	}
}

func TestWorkerReleaseHoldBlockedGrantIsFencedWithoutRequeue(t *testing.T) {
	f := releaseHeldFixture(t)
	p := heldReleaseParams(t, f)
	if _, err := f.store.DB().Exec(`UPDATE tasks SET status='blocked' WHERE id=?`, f.taskID); err != nil {
		t.Fatal(err)
	}
	raw, err := f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		t.Fatal(err)
	}
	result, err := public.DecodeWorkerReleaseHoldResult(raw)
	if err != nil || result.Audit.QueueEffect != "not_runnable" {
		t.Fatal("blocked task reopened", err)
	}
	var status string
	var generation string
	if err = f.store.DB().QueryRow(`SELECT status,lease_generation FROM task_queue WHERE task_id=?`, f.taskID).Scan(&status, &generation); err != nil || status != "failed" || generation == f.lease.LeaseGeneration {
		t.Fatal("original grant remains authoritative", err)
	}
}

func TestWorkerReleaseHoldSchedulerCrashWithoutCompletionLock(t *testing.T) {
	f, registry, b, lease, selected := schedulerAcceptedWorker(t)
	audit := newExecutionMutationAudit()
	audit.track(t, b)
	t.Cleanup(func() { audit.check(t) })
	b.processDrainDeclared = true
	if _, err := f.store.DB().Exec(`UPDATE task_queue SET process_drain_hold_required=1,lease_expires_at='2000-01-01T00:00:00.000000000Z' WHERE run_id=?`, lease.Run.RunID); err != nil {
		t.Fatal(err)
	}
	request := public.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
	if _, err := registry.HandleRequest(t.Context(), "crash", "daemon", public.MethodSchedulerDispatchReconcile, redispatchRaceJSON(t, request)); err != nil {
		t.Fatal(err)
	}
	holds, err := f.store.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal("crash not held", err)
	}
	intent := public.WorkerReleaseHoldParams{HoldID: holds[0].ID, ExpectedHoldRevision: holds[0].Revision, OperationID: uuid.NewString(), Reason: "accept unknown crash drain"}
	raw, err := b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, intent))
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := public.DecodeWorkerReleaseHoldResult(raw)
	if err != nil || receipt.Audit.QueueEffect != "requeued" {
		t.Fatal("retained scheduler row not eligible", err)
	}
	// AC 9: this successor control explicitly selects existing isolation.
	restarted := audit.track(t, newEscalateCrashBackend(t, f.store, selected.RepoRoot))
	if err := restarted.ownerLeaser().ConfigureProcessWorkspaceProfile(public.ProcessDrainWorkspaceLeaseIsolated); err != nil {
		t.Fatal(err)
	}
	next, err := restarted.ownerLeaser().LeaseTask(t.Context())
	if err != nil || next.TaskID != lease.TaskID || next.Run.Attempt != lease.Run.Attempt+1 {
		t.Fatal("missing one scheduler successor", err)
	}
}

func TestWorkerHeldListProjectsOrphansAndPlainCompatibility(t *testing.T) {
	t.Parallel()
	f := releaseHeldFixture(t)
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root))
	if err != nil {
		t.Fatal(err)
	}
	orphanReader, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	f.audit.track(t, orphanReader)
	orphanReader.processDrainDeclared = true
	port, ok := any(orphanReader).(interface {
		handleWorkerList(context.Context, json.RawMessage) (json.RawMessage, error)
	})
	if !ok {
		t.Fatal("missing provider held-list projection")
	}
	raw, err := port.handleWorkerList(t.Context(), json.RawMessage(`{"include_process_drains":true}`))
	if err != nil {
		t.Fatal(err)
	}
	result, err := host.DecodeWorkerListResult(raw, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Workers) != 1 || len(result.Workers[0].ProcessDrains) != 1 {
		t.Fatal("orphaned hold hidden")
	}
	held := result.Workers[0].ProcessDrains[0]
	if held.HoldID == "" || held.HoldRevision != 1 || held.ExecutionCorrelation != "available" || held.ExecutionID != f.lease.ExecutionID {
		t.Fatal("hold identity lost")
	}
}

func TestProcessWorkspaceProfileRegistrationIsImmutable(t *testing.T) {
	t.Parallel()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	b := f.backend("profile-worker")
	b.processDrainDeclared = true
	labels := map[string]string{coreworker.ProjectRootLabel: f.root, public.ProcessDrainWorkspaceLabel: public.ProcessDrainWorkspacePersistentRoot}
	identity := coreworker.WorkerIdentity{WorkerID: "profile-worker", MaxParallel: 2, Engines: []string{"engine"}, Labels: labels}
	redispatchRaceMustCall(t, b.handleRegister, host.WorkerRegisterParams{Identity: identity})
	original := b.snapshotBinding()
	labels[public.ProcessDrainWorkspaceLabel] = public.ProcessDrainWorkspaceLeaseIsolated
	if original.workspaceProfile != public.ProcessDrainWorkspacePersistentRoot {
		t.Fatal("caller relabeled published binding")
	}
	redispatchRaceMustCall(t, b.handleRegister, host.WorkerRegisterParams{Identity: identity})
	next := b.snapshotBinding()
	if next == original || next.workspaceProfile != public.ProcessDrainWorkspaceLeaseIsolated || original.workspaceProfile != public.ProcessDrainWorkspacePersistentRoot {
		t.Fatal("registration shortcut ignored profile or changed old binding")
	}
	plain, err := b.handleWorkerList(t.Context(), json.RawMessage("null"))
	if err != nil || string(plain) != `{"workers":[]}` {
		t.Fatalf("plain listing contract changed: %s %v", plain, err)
	}
}
