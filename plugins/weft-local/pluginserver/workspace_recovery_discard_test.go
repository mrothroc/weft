package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/executor"

	"github.com/google/uuid"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestWorkspaceRecoveryDiscardHeldRegisteredStrictIngress(t *testing.T) {
	t.Parallel()
	store, root := newEscalateCrashStore(t)
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	RegisterDaemonWorkerHandlers(registry, p)
	_, err = registry.HandleRequest(context.Background(), "discard-test", "daemon", public.MethodWorkspaceRecoveryDiscardHeld, json.RawMessage(`{"actor":"caller"}`))
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != public.CodeInvalidParams {
		t.Fatalf("discard method lacks strict ingress: %v", err)
	}
}

// heldTmpdirDiscardFixture holds a leased tmpdir row through the worker's own
// RPC and returns the operator intent read from the recovery listing.
func heldTmpdirDiscardFixture(t *testing.T, keepLock bool) (*terminalLockFixture, public.WorkspaceRecoveryDiscardHeldParams, string) {
	t.Helper()
	f := newTerminalLockFixtureWithKind(t, newExecutionMutationAudit(), public.ExternalEffectWorkspaceTmpdir)
	f.b.processDrainDeclared = true
	// The worker holds the allocation acquisition recorded for this grant,
	// beneath the registered tmpdir allocation root.
	locator, err := executor.TmpdirAllocationPath(testTmpdirAllocationRoot(), executor.LeaseRef{Token: f.lease.LeaseToken, Generation: f.lease.LeaseGeneration})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(locator, "checkout"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(locator) })
	// Follow the worker: lock and acknowledge, enter checked work, then the
	// run body's deferred unlock returns before the recovery hold is sent.
	// A killed worker (keepLock) never reaches that unlock.
	f.lock()
	f.enterCheckedWork()
	if !keepLock {
		if _, err := f.b.handleExecutionUnlock(t.Context(), redispatchRaceJSON(t, f.lockParams(f.lease, "worker"))); err != nil {
			t.Fatal(err)
		}
	}
	// The host opens the run's session with this lease metadata.
	if _, err := f.store.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: f.taskID, AgentID: "worker", RepoRoot: f.root,
		ExecutionSource: "daemon.worker", BaselineGitSHA: "baseline", Metadata: map[string]string{"run_id": f.lease.Run.RunID,
			"lease_queue_row_id": f.lease.LeaseToken, "lease_generation": f.lease.LeaseGeneration, "lease_worker_id": "worker"}}); err != nil {
		t.Fatal(err)
	}
	binding := redispatchRaceBinding(f.lease)
	if _, err := f.b.handleHoldWorkspaceRecovery(t.Context(), public.WorkerHoldWorkspaceRecoveryParams{WorkerExecutionBinding: binding,
		Reason: public.TmpdirRecoveryHoldReason, RuntimeLocator: locator}); err != nil {
		t.Fatal(err)
	}
	holds, err := f.store.ListWorkspaceRecoveryHolds(t.Context(), f.root)
	if err != nil || len(holds) != 1 || holds[0].LeaseFingerprint == "" {
		t.Fatalf("held row is not listed: %+v err=%v", holds, err)
	}
	return f, public.WorkspaceRecoveryDiscardHeldParams{LeaseFingerprint: holds[0].LeaseFingerprint,
		ExpectedLeaseGeneration: holds[0].LeaseGeneration, OperationID: uuid.NewString(), Reason: "exported the checkout"}, locator
}

func discardKind(t *testing.T, err error) string {
	t.Helper()
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) {
		t.Fatalf("want protocol refusal, got %v", err)
	}
	return protocol.ErrorKind()
}

func TestWorkspaceRecoveryDiscardHeldOperatorPath(t *testing.T) {
	f, p, locator := heldTmpdirDiscardFixture(t, false)
	prior := processHoldReleaseEUID
	t.Cleanup(func() { processHoldReleaseEUID = prior })

	processHoldReleaseEUID = func() int { return -1 }
	if _, err := f.b.handleDiscardHeldTmpdirRecovery(t.Context(), redispatchRaceJSON(t, p)); discardKind(t, err) != public.ErrorKindTmpdirRecoveryOperatorRequired {
		t.Fatal("missing credentials accepted")
	}
	processHoldReleaseEUID = func() int { return 501 }
	t.Setenv("WEFT_WORKER_CREDENTIAL", "worker-token-canary")
	if _, err := f.b.handleDiscardHeldTmpdirRecovery(t.Context(), redispatchRaceJSON(t, p)); discardKind(t, err) != public.ErrorKindTmpdirRecoveryOperatorRequired {
		t.Fatal("worker credential accepted")
	}
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")

	// The retained process-capacity debt is released first, on its own audit.
	if _, err := f.b.handleDiscardHeldTmpdirRecovery(t.Context(), redispatchRaceJSON(t, p)); discardKind(t, err) != public.ErrorKindTmpdirRecoveryProcessHeld {
		t.Fatal("discard bypassed the process-capacity hold")
	}
	if _, err := f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, heldReleaseParams(t, f))); err != nil {
		t.Fatal(err)
	}
	stale := p
	stale.OperationID = uuid.NewString()
	stale.ExpectedLeaseGeneration = f.lease.LeaseGeneration + "0"
	if _, err := f.b.handleDiscardHeldTmpdirRecovery(t.Context(), redispatchRaceJSON(t, stale)); discardKind(t, err) != public.ErrorKindTmpdirRecoveryConflict {
		t.Fatal("stale generation accepted")
	}
	if before := f.task(); before.ClaimedBy != "worker" {
		t.Fatalf("fixture claim = %q", before.ClaimedBy)
	}

	raw, err := f.b.handleDiscardHeldTmpdirRecovery(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		t.Fatal(err)
	}
	r, err := public.DecodeWorkspaceRecoveryDiscardHeldResult(raw)
	if err != nil || r.Replayed || r.Audit.Actor != "uid:501" || r.Audit.TaskEffect != "released" || r.Audit.RuntimeLocator != locator {
		t.Fatalf("receipt: %+v err=%v", r, err)
	}
	task := f.task()
	if task.ClaimedBy != "" || task.Status != model.TaskStatusTodo {
		t.Fatalf("task not freed for redispatch: %+v", task)
	}
	var status string
	if err := f.store.DB().QueryRow(`SELECT status FROM task_queue WHERE id=?`, f.lease.LeaseToken).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("queue row status=%q err=%v", status, err)
	}
	if _, err := os.Stat(filepath.Join(locator, "checkout")); err != nil {
		t.Fatalf("allocation touched: %v", err)
	}
	if active, revoked := activeRunSessions(t, f); active != 0 || revoked != 1 {
		t.Fatalf("run sessions active=%d revoked=%d, want 0 and 1", active, revoked)
	}

	restarted := f.backend("worker")
	again, err := restarted.handleDiscardHeldTmpdirRecovery(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		t.Fatal(err)
	}
	replay, err := public.DecodeWorkspaceRecoveryDiscardHeldResult(again)
	if err != nil || !replay.Replayed || replay.Audit != r.Audit {
		t.Fatalf("replay across restart: %+v err=%v", replay, err)
	}
	if next, err := restarted.ownerLeaser().LeaseTask(t.Context()); next != nil || !errors.Is(err, sqlite.ErrQueueEmpty) {
		t.Fatalf("discarded row reached admission: %+v err=%v", next, err)
	}
}

func activeRunSessions(t *testing.T, f *terminalLockFixture) (active, revoked int) {
	t.Helper()
	if err := f.store.DB().QueryRow(`SELECT count(*) FILTER (WHERE status='active'), count(*) FILTER (WHERE status='revoked')
		FROM work_sessions WHERE task_id=? AND json_extract(metadata_json,'$.lease_queue_row_id')=?`, f.taskID, f.lease.LeaseToken).Scan(&active, &revoked); err != nil {
		t.Fatal(err)
	}
	return active, revoked
}

// A worker killed mid-run keeps its completion lock. After the audited
// process-hold release, discard retires that exact lock with the claim and
// session, so the task returns to todo instead of staying stuck.
func TestWorkspaceRecoveryDiscardHeldRetiresKilledWorkersLock(t *testing.T) {
	f, p, _ := heldTmpdirDiscardFixture(t, true)
	prior := processHoldReleaseEUID
	t.Cleanup(func() { processHoldReleaseEUID = prior })
	processHoldReleaseEUID = func() int { return 501 }
	before := f.task()
	if before.LockedBy != "worker" || before.ClaimedBy != "worker" {
		t.Fatalf("fixture custody: locked=%q claimed=%q", before.LockedBy, before.ClaimedBy)
	}
	activeBefore, _ := activeRunSessions(t, f)
	if activeBefore != 1 {
		t.Fatalf("fixture has %d active run sessions, want 1", activeBefore)
	}
	if _, err := f.b.handleDiscardHeldTmpdirRecovery(t.Context(), redispatchRaceJSON(t, p)); discardKind(t, err) != public.ErrorKindTmpdirRecoveryProcessHeld {
		t.Fatal("discard retired a lock while the process-capacity hold is held")
	}
	if got := f.task(); got.LockedBy != "worker" || got.ClaimedBy != "worker" {
		t.Fatalf("refused discard changed custody: %+v", got)
	}
	if _, err := f.b.handleReleaseHold(t.Context(), redispatchRaceJSON(t, heldReleaseParams(t, f))); err != nil {
		t.Fatal(err)
	}
	raw, err := f.b.handleDiscardHeldTmpdirRecovery(t.Context(), redispatchRaceJSON(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if r, err := public.DecodeWorkspaceRecoveryDiscardHeldResult(raw); err != nil || r.Audit.TaskEffect != "released" {
		t.Fatalf("receipt: %+v err=%v", r, err)
	}
	after := f.task()
	if after.LockedBy != "" || after.ClaimedBy != "" || after.Status != model.TaskStatusTodo {
		t.Fatalf("task still stuck after discard: %+v", after)
	}
	var locks int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM task_completion_locks WHERE task_id=?`, f.taskID).Scan(&locks); err != nil || locks != 0 {
		t.Fatalf("completion lock record remains: %d err=%v", locks, err)
	}
	if active, revoked := activeRunSessions(t, f); active != 0 || revoked != 1 {
		t.Fatalf("run sessions active=%d revoked=%d, want 0 and 1", active, revoked)
	}
}
