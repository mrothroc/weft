package pluginserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

type schedulerHostFixture struct {
	f        *redispatchFixture
	root     string
	registry *Registry
	queue    *mcp.ProtocolEnqueuer
	deps     dispatch.Deps
}

func newSchedulerHostFixture(t testing.TB, f *redispatchFixture) *schedulerHostFixture {
	running := "in_progress"
	if _, err := f.store.UpdateRelease(t.Context(), f.releaseID, model.UpdateRelease{Status: &running}); err != nil {
		t.Fatal(err)
	}
	t.Helper()
	root := f.store.WorkflowProjectRoot()
	resolver := fixtureresolver.ActiveAtRoot(t, root)
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r := NewRegistry()
	RegisterPluginHandlers(r, p)
	if _, err = RegisterDaemonSchedulerHandlers(r, p); err != nil {
		t.Fatal(err)
	}
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		data, err := r.HandleRequest(ctx, "producer-host", "daemon", method, raw)
		return data, schedulerResponseEvidence(err)
	}
	q := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
	deps := dispatch.Deps{ProcessResolver: resolver, ProjectRoot: root, Enqueuer: q, AdmissionJournal: admissionstore.New(filepath.Join(root, ".weft", "daemon.db")), Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(f.store)}, BootConfig: dispatch.ConfigSnapshot{DefaultExecutor: "engine", ExecutionTimeout: time.Second}}
	return &schedulerHostFixture{f: f, root: root, registry: r, queue: q, deps: deps}
}
func (h *schedulerHostFixture) backend(t testing.TB) dispatch.SchedulerBackend {
	t.Helper()
	backend, ok := any(h.queue).(dispatch.SchedulerBackend)
	if !ok {
		t.Fatal("protocol enqueuer has no typed producer backend")
	}
	return backend
}
func (h *schedulerHostFixture) producer(t testing.TB) *daemon.Producer {
	t.Helper()
	backend, ok := any(h.queue).(dispatch.SchedulerBackend)
	if !ok {
		t.Fatal("protocol enqueuer has no typed producer backend")
	}
	p, err := daemon.NewProducer(daemon.Config{MaxConcurrent: 1, DispatchInterval: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(h.deps), Backend: backend, Scope: weftlocal.NewSDLCScopeProvider(h.f.store)})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func schedulerHostWorker(t *testing.T, f *redispatchFixture, declared ...bool) (*daemonWorkerBackend, daemonproto.WorkerLeaseResult) {
	t.Helper()
	return schedulerHostWorkerWithKind(t, f, "", declared...)
}

func schedulerHostWorkerWithKind(t *testing.T, f *redispatchFixture, kind string, declared ...bool) (*daemonWorkerBackend, daemonproto.WorkerLeaseResult) {
	t.Helper()
	root := f.store.WorkflowProjectRoot()
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	b, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	// AC 9: explicit undeclared controls retain historical expiry recovery.
	// The shipped/default provider policy stays declared.
	if len(declared) != 0 {
		b.processDrainDeclared = declared[0]
	}
	registration := bindingRegisterParams("host-worker", root)
	if kind != "" {
		registration.Identity.Labels[daemonproto.ExternalEffectWorkspaceKindLabel] = kind
		if kind == daemonproto.ExternalEffectWorkspaceTmpdir {
			registration.Identity.Labels[daemonproto.ExternalEffectRuntimeLocatorLabel] = testTmpdirAllocationRoot()
		}
	}
	if _, err = schedulerWorkerCall(t, b.handleRegister, registration); err != nil {
		t.Fatal(err)
	}
	raw, err := schedulerWorkerCall(t, b.handleLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := daemonproto.DecodeWorkerLease(raw)
	if err != nil || lease.LeaseToken == "" {
		t.Fatalf("host worker lease: %+v %v", lease, err)
	}
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	if _, err = schedulerWorkerCall(t, b.handleAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &ref}, LeaseToken: lease.LeaseToken}); err != nil {
		t.Fatal(err)
	}
	return b, lease
}
func TestSchedulerProducer_HostRestart(t *testing.T) {
	testEffectExpiryVariants(t, testSchedulerHostRestart)
}

func testSchedulerHostRestart(t *testing.T, nonManaged bool) {
	// AC 9 legacy control: only an undeclared grant may be restored by
	// expiry. Declared unknown grants are covered by the retained-hold tests.

	for _, phase := range []string{"queued", "leased", "expired_lease_first_pass"} {
		t.Run(phase, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "durable scheduler run")
			h := newSchedulerHostFixture(t, f)
			if err := h.producer(t).Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			var run, key string
			if err := f.store.DB().QueryRow("SELECT run_id,admission_key FROM task_queue WHERE task_id=?", task).Scan(&run, &key); err != nil {
				t.Fatal(err)
			}
			var lease daemonproto.WorkerLeaseResult
			if phase != "queued" {
				_, lease = schedulerExpiryWorker(t, f, expiryFixtureWorkspaceKind(nonManaged))
				if phase == "expired_lease_first_pass" {
					if _, err := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), lease.LeaseToken); err != nil {
						t.Fatal(err)
					}
				}
			}
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if err := cold.producer(t).Pass(t.Context()); err != nil {
				t.Fatalf("one cold pass: %v", err)
			}
			var count int
			if err := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=?", task, run, key).Scan(&count); err != nil || count != 1 {
				t.Fatalf("restart changed admitted identity: %d %v", count, err)
			}
			if n, err := cold.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); err != nil || n != 1 {
				t.Fatalf("cold cap lost run: %d %v", n, err)
			}
			if phase == "expired_lease_first_pass" {
				if !nonManaged {
					schedulerAssertEffectHeld(t, f, lease, "claimed")
					return
				}
				f.assertLifecycle(t, task, "todo", "")
				var status string
				if err := f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", run).Scan(&status); err != nil || status != "pending" {
					t.Fatalf("first-pass expiry: %s %v", status, err)
				}
			}
		})
	}
}
func TestSchedulerProducer_HostCapacityCrashWindows(t *testing.T) {
	for _, window := range []string{"crash_before_send", "lost_no_work_reply", "delayed_acquire_after_resolution"} {
		t.Run(window, func(t *testing.T) {
			f := newRedispatchFixture(t)
			h := newSchedulerHostFixture(t, f)
			contract, err := h.backend(t).SchedulerDispatchContract(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			request := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: "crashed-reservation", ProviderNamespace: contract.ProviderNamespace, RepoRoot: h.root, ProducerID: "old-producer", Window: daemonproto.FrontierWindow{IDs: []string{f.releaseID}}}
			request.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(request)
			if err != nil {
				t.Fatal(err)
			}
			slot, _, err := h.deps.AdmissionJournal.ReserveSchedulerCapacity(t.Context(), request, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = h.deps.AdmissionJournal.MarkSchedulerLeaseIntent(t.Context(), slot); err != nil {
				t.Fatal(err)
			}
			if window == "lost_no_work_reply" {
				sealed, err := h.backend(t).AcquireSchedulerLease(t.Context(), request)
				if err != nil || sealed.State != "sealed_no_grant" {
					t.Fatalf("lost no-work setup: %+v %v", sealed, err)
				}
			}
			f.createTask(t, "new work after crash")
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if err = cold.producer(t).Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			old, err := cold.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), request.ReservationID)
			if err != nil || old.RetiredAt == nil {
				t.Fatalf("unknown R never retired: %+v %v", old, err)
			}
			if n, err := cold.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); err != nil || n != 1 {
				t.Fatalf("freed quota not reused: %d %v", n, err)
			}
			canary := f.createTask(t, "must not be claimed by delayed R")
			delayed, err := cold.backend(t).AcquireSchedulerLease(t.Context(), request)
			if err != nil || delayed.State != "sealed_no_grant" || delayed.Grant != nil {
				t.Fatalf("delayed old request claimed work: %+v %v", delayed, err)
			}
			f.assertLifecycle(t, canary, "todo", "")
		})
	}
}

func TestSchedulerProducer_HostTerminalCapacity(t *testing.T) {
	f := newRedispatchFixture(t)
	first := f.createTask(t, "first scheduler run")
	h := newSchedulerHostFixture(t, f)
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := f.createTask(t, "waits for terminal capacity")
	b, lease := schedulerHostWorker(t, f)
	if lease.TaskID != first {
		t.Fatalf("first run changed: %s", lease.TaskID)
	}
	enterSchedulerWorkerCheckedWork(t, b, lease)
	ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
	if _, err := schedulerWorkerCall(t, b.handleComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &ref}, LeaseToken: lease.LeaseToken}); err != nil {
		t.Fatal(err)
	}
	cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
	if err := cold.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending'", second).Scan(&n); err != nil || n != 1 {
		t.Fatalf("accepted terminal failed to retire quota for next run: %d %v", n, err)
	}
	if n, err := cold.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); err != nil || n != 1 {
		t.Fatalf("terminal quota count=%d %v", n, err)
	}
}
