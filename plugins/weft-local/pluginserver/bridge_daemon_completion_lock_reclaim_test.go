package pluginserver

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestDaemonWorker_DelayedDeadHolderTerminalAfterDifferentRowReclaim(t *testing.T) {
	testDelayedDeadHolderAfterDifferentRowReclaim(t, "terminal")
}

func TestDaemonWorker_DelayedDeadHolderRenewalAfterDifferentRowReclaim(t *testing.T) {
	testDelayedDeadHolderAfterDifferentRowReclaim(t, "renewal")
}

func TestDaemonWorker_TerminalAfterSameAcquisitionCrossBackendUnlock(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit())
			f.lock()
			if kind == "complete" {
				f.enterCheckedWork()
			}
			checkpoint := executor.BuildGateCheckpoint(executor.GateCheckpointParams{
				TaskID: f.taskID, LeaseToken: f.lease.LeaseToken,
				LeaseGeneration: f.lease.LeaseGeneration, ExecutionID: f.lease.ExecutionID,
				WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}, RequiredEngine: "codex",
			})
			if err := sqlite.NewSQLiteCheckpointStore(f.store.DB()).SaveCheckpoint(t.Context(), checkpoint); err != nil {
				t.Fatal(err)
			}
			other := f.backend("worker")
			redispatchRaceMustCall(t, other.handleRenew, redispatchRaceBinding(f.lease))
			if _, err := other.handleExecutionLock(t.Context(), redispatchRaceJSON(t, f.lockParams(f.lease, "worker"))); err != nil {
				t.Fatalf("cross-backend same-acquisition lock admission refused: %v", err)
			}
			redispatchRaceMustCall(t, other.handleExecutionUnlock, f.lockParams(f.lease, "worker"))
			if f.task().LockedBy != "" || !f.capture().lockHeld {
				t.Fatal("cross-backend unlock did not leave the original held capture with an empty lock")
			}
			t.Logf("cross-backend unlock commit barrier: task=%s queue=%s", f.read("get"), f.read("list_queue"))
			if err := f.report(t.Context(), kind); err != nil {
				t.Fatalf("valid terminal report refused after cross-backend same-acquisition unlock: %v", err)
			}
			want := map[string]string{"complete": "completed", "fail": "blocked", "escalate": "escalated"}[kind]
			if task := f.task(); string(task.Status) != want || task.LockedBy != "" || f.capture().lockHeld {
				t.Fatalf("cross-backend terminal did not settle the empty pair: task=%+v capture=%+v", task, f.capture())
			}
		})
	}
}

func TestDaemonWorker_DelayedDeadHolderTerminalComparesHoldingAcquisition(t *testing.T) {
	testDelayedDeadHolderAfterDifferentRowReclaim(t, "terminal", true)
}
func TestDaemonWorker_LateOrdinaryUnlockComparesHoldingAcquisition(t *testing.T) {
	testDelayedDeadHolderAfterDifferentRowReclaim(t, "unlock", true)
}
func testDelayedDeadHolderAfterDifferentRowReclaim(t *testing.T, operation string, missingFence ...bool) {
	t.Helper()
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	clock := &renewalClock{now: time.Now().UTC()}
	if err := f.b.ownerLeaser().ConfigureLeaseClock(5*time.Second, clock.read); err != nil {
		t.Fatal(err)
	}
	redispatchRaceMustCall(t, f.b.handleRenew, redispatchRaceBinding(f.lease))
	// Separate store handles model separate plugin processes: each pool has
	// one connection, and A's deferred transaction must not prevent B entering.
	otherStore, err := sqlite.New(f.root+"/escalate-crash.db", f.root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = otherStore.Close() })
	other := *f
	other.store = otherStore
	next := other.backend("worker")
	if err := next.ownerLeaser().ConfigureLeaseClock(time.Hour, clock.read); err != nil {
		t.Fatal(err)
	}
	successor := f.acquire(next)
	if successor.LeaseToken == f.lease.LeaseToken {
		t.Fatal("counterexample requires a different successor queue row")
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(otherStore), weftlocal.WithProjectRoot(f.root))
	if err != nil {
		t.Fatal(err)
	}
	f.reads = NewRegistry()
	RegisterPluginHandlers(f.reads, plugin)
	clock.advance(4 * time.Second)

	sampled, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var sampleOnce, resumeOnce sync.Once
	// Renewal pauses at its read-only preflight, before writer acquisition.
	frozen := clock.read()
	release := func() { resumeOnce.Do(func() { close(resume) }) }
	defer release()
	if err := f.b.ownerLeaser().ConfigureLeaseClock(5*time.Second, func() time.Time {
		value := clock.read()
		if operation == "unlock" || operation == "terminal" {
			// Frozen authority isolates the durable lock-receipt comparison.
			return frozen
		}
		sampleOnce.Do(func() {
			close(sampled)
			<-resume
		})
		return value
	}); err != nil {
		t.Fatal(err)
	}
	if operation == "unlock" || operation == "terminal" {
		// Unlock has no preflight; terminal skips its scoped preflight under
		// workerMutationKey. Pause both before WithTx reserves the writer.
		f.b.store = beforeCompletionMutationStore{Store: f.b.store, before: func() {
			sampleOnce.Do(func() { close(sampled); <-resume })
		}}
	}
	binding := redispatchRaceBinding(f.lease)
	complete := redispatchRaceJSON(t, daemonproto.WorkerCompleteParams{
		WorkerExecutionBinding: binding, LeaseToken: f.lease.LeaseToken,
		Result: executor.RunResult{Success: true},
	})
	renew := redispatchRaceJSON(t, binding)
	var operationErr error
	go func() {
		defer close(done)
		switch operation {
		case "terminal":
			_, operationErr = f.b.handleComplete(context.Background(), complete)
		case "unlock":
			_, operationErr = f.b.handleExecutionUnlock(context.Background(), redispatchRaceJSON(t, f.lockParams(f.lease, "worker")))
		default:
			_, operationErr = f.b.handleRenew(context.Background(), renew)
		}
	}()
	defer func() {
		release()
		waitTerminalSignal(t, done, "delayed holder operation returned")
	}()
	waitTerminalSignal(t, sampled, "old holder paused before writer serialization")
	// Fail immediately if the barrier prevents the competing writer entering.
	var busyTimeout int
	if err := otherStore.DB().QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if _, err := otherStore.DB().ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	_, writerErr := otherStore.DB().ExecContext(t.Context(), "UPDATE task_queue SET id=id WHERE 0")
	_, restoreErr := otherStore.DB().ExecContext(t.Context(), fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeout))
	if writerErr != nil {
		t.Fatalf("old holder barrier is holding SQLite's writer: %v", writerErr)
	}
	if restoreErr != nil {
		t.Fatalf("restore competing connection busy timeout: %v", restoreErr)
	}
	clock.advance(time.Second)

	redispatchRaceMustCall(t, next.handleExecutionLock, f.lockParams(successor, "worker"))
	if len(missingFence) > 0 && missingFence[0] {
		// Fault injection isolates durable comparison from the generation fence.
		result, err := otherStore.DB().Exec(`UPDATE task_queue SET lease_generation=? WHERE id=?`, f.lease.LeaseGeneration, f.lease.LeaseToken)
		if err != nil {
			t.Fatal(err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			t.Fatal("missing-fence fault not applied")
		}
	}
	before := f.task()
	t.Logf("real different-row reclaim barrier: task=%s queue=%s audits=%s", f.read("get"), f.read("list_queue"), f.read("list_gate_evaluations"))
	release()
	waitTerminalSignal(t, done, "delayed holder operation returned")
	after := f.task()
	t.Logf("after delayed %s: error=%v task=%s queue=%s audits=%s", operation, operationErr, f.read("get"), f.read("list_queue"), f.read("list_gate_evaluations"))
	if operation == "terminal" && after.LockedBy != "worker" {
		t.Fatal("delayed dead-holder terminal cleared successor lock after different-row reclaim")
	}
	if operation == "unlock" && after.LockedBy != "worker" {
		t.Fatal("late ordinary unlock cleared successor holding acquisition")
	}
	if operation == "terminal" && len(missingFence) == 0 && operationErr != nil && !strings.Contains(operationErr.Error(), "LEASE_LOST") {
		t.Fatalf("delayed dead-holder terminal reached handler after different-row reclaim (expected generation refusal): %v", operationErr)
	}
	if operation == "renewal" {
		reason, err := next.ownerLeaser().CheckLeaseRef(context.Background(), *binding.Lease)
		if err != nil {
			t.Fatal(err)
		}
		if reason == "" {
			t.Fatal("delayed dead-holder renewal revived retired acquisition after different-row reclaim")
		}
	}
	if operationErr == nil {
		t.Fatalf("delayed dead-holder %s authorized after different-row reclaim", operation)
	}
	if after.LockedBy != before.LockedBy || after.ClaimedBy != before.ClaimedBy || after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("refused delayed %s changed successor task: before=%+v after=%+v", operation, before, after)
	}
}

// beforeCompletionMutationStore is test-local: the embedded store still owns
// transaction creation, all guarded effects, commit and rollback.
type beforeCompletionMutationStore struct {
	storage.Store
	before func()
}

func (s beforeCompletionMutationStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	s.before()
	return s.Store.WithTx(ctx, fn)
}
