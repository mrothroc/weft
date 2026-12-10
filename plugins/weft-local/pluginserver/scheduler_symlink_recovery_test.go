package pluginserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestSchedulerRecoveryAcrossSymlinkRoots(t *testing.T) {
	for _, name := range []string{"recover_lock", "recover_session", "cancel_lock"} {
		t.Run(name, func(t *testing.T) {
			physical, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(t.TempDir(), "checkout")
			if err = os.Symlink(physical, alias); err != nil {
				t.Fatal(err)
			}
			schedulerRoot, workerRoot := physical, alias
			if name == "recover_session" {
				schedulerRoot, workerRoot = alias, physical
			}
			f, deps, request := schedulerUnleasedServiceFixtureFor(t, newRedispatchFixtureAtRoot(t, schedulerRoot), nil)
			selected := schedulerProducerLeaseCall(t, f, request)
			prepared, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			defer prepared.FinalizeSession(t.Context())
			if _, err = prepared.Submit(t.Context()); err != nil {
				t.Fatal(err)
			}
			b := newEscalateCrashBackend(t, f.store, schedulerRoot)
			b.processDrainDeclared = false
			host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
			b.captureProcessHost = func(context.Context) (daemonproto.ProcessHostIdentity, error) { return host, nil }
			const worker = "scheduler-alias-worker"
			registration := bindingRegisterParams(worker, workerRoot)
			// Re-dispatch is the subject: an expired tmpdir run is held instead.
			registration.Identity.Labels[daemonproto.ExternalEffectWorkspaceKindLabel] = daemonproto.ExternalEffectWorkspaceProject
			redispatchRaceMustCall(t, b.handleRegister, registration)
			raw := redispatchRaceMustCall(t, b.handleLease, daemonproto.WorkerLeaseParams{
				ProcessDrainVersion: 1, ProcessHost: host, RunContractVersion: daemonproto.RunContractVersion,
			})
			lease, err := daemonproto.DecodeWorkerLeaseForRecovery(raw)
			if err != nil {
				t.Fatal(err)
			}
			binding := characterizationBinding(lease)
			redispatchRaceMustCall(t, b.handleExecutionLock, hostproto.LockParams{WorkerExecutionBinding: binding, TaskID: lease.TaskID, LockerID: worker})
			redispatchRaceMustCall(t, b.handleAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken})

			projection, err := schedulerPolicyReconcile(t, f, selected, lease.Run.RunID)
			if err != nil || len(projection.Observations) != 1 {
				t.Fatalf("read live run: %+v, %v", projection, err)
			}
			observation := projection.Observations[0]
			sessionID := observation.Lifecycle.Binding.SessionID
			session, err := f.store.GetWorkSession(t.Context(), sessionID)
			if err != nil || session.RepoRoot != schedulerRoot || session.Status != model.WorkSessionStatusActive {
				t.Fatalf("expected active session at %q: %+v, %v", schedulerRoot, session, err)
			}
			var queueRoot, effectState, lockRoot string
			if err = f.store.DB().QueryRow("SELECT project_root,external_effect_recovery_state FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&queueRoot, &effectState); err != nil || queueRoot != physical || effectState != "out_of_scope" {
				t.Fatalf("queue root = %q, effect state = %q, error = %v, want %q and out_of_scope", queueRoot, effectState, err, physical)
			}
			if err = f.store.DB().QueryRow("SELECT lease_root FROM task_completion_locks WHERE task_id=?", lease.TaskID).Scan(&lockRoot); err != nil || lockRoot != workerRoot {
				t.Fatalf("lock root = %q, %v, want %q", lockRoot, err, workerRoot)
			}

			wantStatus, wantSession := "pending", model.WorkSessionStatusRevoked
			if name == "cancel_lock" {
				wantStatus, wantSession = "failed", model.WorkSessionStatusCancelled
				command := daemonproto.SchedulerDispatchCancelParams{
					Version: 1, Origin: observation.Transfer.Origin, EffectID: "cancel-symlink-root",
					Target: &daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: observation.Lifecycle.Binding, Handle: observation.Lifecycle.Handle, ExpectedProviderNamespace: selected.ProviderNamespace},
				}
				command.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(command)
				if err != nil {
					t.Fatal(err)
				}
				r := schedulerProjectionRegistry(t, f)
				raw, err = r.HandleRequest(t.Context(), "cancel-symlink-root", "daemon", daemonproto.MethodSchedulerDispatchCancel, daemonDesignParams(t, command))
				if err != nil {
					t.Fatalf("cancel alias-rooted worker grant: %v", err)
				}
				receipt, err := daemonproto.DecodeSchedulerDispatchCancelResult(raw)
				if err != nil || receipt.Result != "applied" {
					t.Fatalf("cancel receipt: %+v, %v", receipt, err)
				}
			} else {
				schedulerPolicyExpire(t, f, lease.Run.RunID)
				if _, err = schedulerPolicyReconcile(t, f, selected, lease.Run.RunID); err != nil {
					t.Fatalf("recover expired grant: %v", err)
				}
			}
			var status string
			var locks int
			if err = f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", lease.Run.RunID).Scan(&status); err != nil || status != wantStatus {
				t.Fatalf("queue status = %q, %v, want %q", status, err, wantStatus)
			}
			if err = f.store.DB().QueryRow("SELECT count(*) FROM task_completion_locks WHERE task_id=?", lease.TaskID).Scan(&locks); err != nil || locks != 0 {
				t.Fatalf("remaining locks = %d, %v", locks, err)
			}
			session, err = f.store.GetWorkSession(t.Context(), sessionID)
			if err != nil || session.Status != wantSession {
				t.Fatalf("session at %q has status %q, %v, want %q", schedulerRoot, session.Status, err, wantSession)
			}
		})
	}
}
