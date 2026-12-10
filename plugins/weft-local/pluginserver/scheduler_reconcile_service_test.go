package pluginserver

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func schedulerProjectionRegistry(t *testing.T, f *redispatchFixture) *Registry {
	t.Helper()
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.store.WorkflowProjectRoot()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r := NewRegistry()
	if _, err = RegisterDaemonSchedulerHandlers(r, p); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSchedulerProducer_ReconcileAdmissionIdentity(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		name := "accepted"
		if corrupt {
			name = "accepted_key_conflict"
		}
		t.Run(name, func(t *testing.T) {
			f, deps, selected := schedulerServiceFixture(t, nil)
			prepared, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			defer prepared.FinalizeSession(t.Context())
			out, err := prepared.Submit(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var admitted string
			if err = f.store.DB().QueryRow("SELECT admission_key FROM task_queue WHERE run_id=?", out.RunID).Scan(&admitted); err != nil {
				t.Fatal(err)
			}
			if corrupt {
				if _, err = f.store.DB().Exec("UPDATE task_queue SET admission_key=? WHERE run_id=?", "wrong-admission-key", out.RunID); err != nil {
					t.Fatal(err)
				}
			}
			p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: deps.ProjectRoot, RunID: out.RunID, Limit: 1}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			raw, err = schedulerProjectionRegistry(t, f).HandleRequest(t.Context(), "projection", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
			if corrupt {
				var protocol *transport.ProtocolError
				if !errors.As(err, &protocol) || protocol.ErrorKind() != daemonproto.ErrorKindLifecycleConflict {
					t.Fatalf("accepted Kp mismatch must be a typed conflict: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("real provider reconcile: %v", err)
			}
			got, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Complete || len(got.Observations) != 1 {
				t.Fatalf("missing exact accepted projection: %+v", got)
			}
			i := got.Observations[0].Identity
			if i.ProviderAdmissionKey != admitted || i.Run.RunID != out.RunID || i.AdmissionKey != selected.AdmissionKey || i.OccurrenceID != selected.OccurrenceID || i.SelectionAcquisitionID != selected.Grant.Acquisition.AcquisitionID || !i.Accepted || i.State != "pending" || i.WorkerGrant != nil {
				t.Fatalf("projection changed persisted identity: %+v", i)
			}
		})
	}
}
