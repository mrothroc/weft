package pluginserver

import (
	"encoding/json"
	"errors"
	"testing"

	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func registerEngineInventory(t *testing.T, f *bindingCharacterizationFixture, engines []string) error {
	t.Helper()
	_, err := f.call(t, daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{WorkerID: "engine-worker", Engines: engines, Labels: map[string]string{coreworker.ProjectRootLabel: f.rootA}}})
	return err
}
func enqueueEngineWork(t *testing.T, f *bindingCharacterizationFixture, id, engine string, priority int) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"required_engine": engine, "task_spec": map[string]string{"prompt": "work"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{TaskID: id, AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), RawPayload: raw, ProjectRoot: f.rootA, Priority: priority}); err != nil {
		t.Fatal(err)
	}
}
func TestWorkerEngineBindingInventory(t *testing.T) {
	f := newWorkerBindingFixture(t)
	if err := registerEngineInventory(t, f, []string{"pi"}); err != nil {
		t.Fatal(err)
	}
	enqueueEngineWork(t, f, "incompatible", "codex", 10)
	enqueueEngineWork(t, f, "compatible", "pi", 0)
	lease, err := preparationLease(t.Context(), f.b)
	if err != nil {
		t.Fatal(err)
	}
	if lease.TaskID != "compatible" || lease.RequiredEngine != "pi" {
		t.Fatalf("registered pi worker acquired incompatible row: task=%s engine=%s", lease.TaskID, lease.RequiredEngine)
	}
}
func TestWorkerEngineBindingReplacement(t *testing.T) {
	f := newWorkerBindingFixture(t)
	if err := registerEngineInventory(t, f, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	before := f.b.snapshotBinding()
	if err := registerEngineInventory(t, f, []string{"codex", "", "codex"}); err != nil {
		t.Fatal(err)
	}
	if before != f.b.snapshotBinding() {
		t.Fatal("equivalent inventory replaced binding")
	}
	lease := f.acquire(t)
	assertWorkerBindingError(t, registerEngineInventory(t, f, []string{"pi"}), transport.ProtocolCodeConflict, workerBindingHeldErrorKind)
	f.must(t, daemonproto.MethodWorkerHeartbeat, nil)
	f.must(t, coreproto.MethodWorkerRenew, characterizationBinding(lease))
	f.ack(t, lease)
	f.fail(t, lease)
	if err := registerEngineInventory(t, f, []string{"pi"}); err != nil {
		t.Fatal(err)
	}
	if before == f.b.snapshotBinding() {
		t.Fatal("changed engine inventory did not replace drained binding")
	}
	enqueueEngineWork(t, f, "next", "pi", 0)
	next, err := preparationLease(t.Context(), f.b)
	if err != nil || next.TaskID != "next" {
		t.Fatalf("new inventory unusable: %+v %v", next, err)
	}
}
func TestWorkerEngineBindingEmptyRecovery(t *testing.T) {
	f := newWorkerBindingFixture(t)
	if err := registerEngineInventory(t, f, nil); err != nil {
		t.Fatal(err)
	}
	enqueueEngineWork(t, f, "pending", "pi", 0)
	_, err := preparationLease(t.Context(), f.b)
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire.Code != daemonproto.CodeNoTasks {
		t.Fatalf("empty registration outcome: %v", err)
	}
	if err := registerEngineInventory(t, f, []string{"pi"}); err != nil {
		t.Fatal(err)
	}
	lease, err := preparationLease(t.Context(), f.b)
	if err != nil || lease.TaskID != "pending" {
		t.Fatalf("nonempty inventory failed to recover: %+v %v", lease, err)
	}
}

func TestWorkerEngineBindingBusy(t *testing.T) {
	f := newWorkerBindingFixture(t)
	if err := registerEngineInventory(t, f, []string{"pi"}); err != nil {
		t.Fatal(err)
	}
	_, done := f.b.beginWorkerRequest(t.Context())
	defer done()
	assertWorkerBindingError(t, registerEngineInventory(t, f, []string{"codex"}), transport.ProtocolCodeConflict, workerBindingBusyErrorKind)
	f.must(t, daemonproto.MethodWorkerHeartbeat, nil)
}

func TestWorkerEngineBindingUnknownOutcome(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{true: "committed", false: "rolled_back"}[committed], func(t *testing.T) {
			f := newWorkerBindingFixture(t)
			if err := registerEngineInventory(t, f, []string{"codex"}); err != nil {
				t.Fatal(err)
			}
			task := f.seed(t)
			f.b.store = &uncertainAcquisitionStore{Store: f.store, committed: committed, failures: 1}
			_, err := preparationLease(t.Context(), f.b)
			requireAcquisitionOutcome(t, err, "unknown", "commit")
			pending := f.b.uncertainLease
			f.b.store = f.store
			f.must(t, daemonproto.MethodWorkerHeartbeat, nil)
			if committed {
				assertWorkerBindingError(t, registerEngineInventory(t, f, []string{"pi"}), transport.ProtocolCodeConflict, workerBindingHeldErrorKind)
			} else if err := registerEngineInventory(t, f, []string{"pi"}); err != nil {
				t.Fatal(err)
			}
			if f.b.uncertainLease != pending {
				t.Fatal("registration cleared or replaced uncertain acquisition")
			}
			if committed {
				lease, err := preparationLease(t.Context(), f.b)
				if err != nil || lease.TaskID != task {
					t.Fatalf("captured committed grant not resolved: %+v %v", lease, err)
				}
				f.ack(t, lease)
				f.fail(t, lease)
				if err := registerEngineInventory(t, f, []string{"pi"}); err != nil {
					t.Fatal(err)
				}
			}
			enqueueEngineWork(t, f, "after-resolution", "pi", 0)
			lease, err := preparationLease(t.Context(), f.b)
			if err != nil || lease.TaskID != "after-resolution" {
				t.Fatalf("changed inventory did not recover: %+v %v", lease, err)
			}
			if f.b.uncertainLease != nil {
				t.Fatal("exact resolution did not clear uncertainty")
			}
			if !committed {
				var status string
				var attempt int
				if err := f.store.DB().QueryRowContext(t.Context(), `SELECT status,run_attempt FROM task_queue WHERE task_id=?`, task).Scan(&status, &attempt); err != nil {
					t.Fatal(err)
				}
				if status != "pending" || attempt != 0 {
					t.Fatalf("rolled-back incompatible admission changed: %s attempt=%d", status, attempt)
				}
			}
		})
	}
}
