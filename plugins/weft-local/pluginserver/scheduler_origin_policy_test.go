package pluginserver

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestSchedulerProducer_CrossOriginPolicy(t *testing.T) {
	var envelope hostproto.EnqueueParams
	f, deps, selected := schedulerServiceFixture(t, func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if method == hostproto.MethodEnqueue {
			if err := json.Unmarshal(raw, &envelope); err != nil {
				return nil, err
			}
		}
		return next(ctx, method, raw)
	})
	own, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer own.FinalizeSession(t.Context())
	foreign := f.createTask(t, "ordinary pool occurrence")
	origin := daemonproto.SchedulerDispatchOrigin{ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, WorkKey: foreign, OccurrenceID: "invented-scheduler-occurrence"}
	origin.AdmissionKey, err = daemonproto.SchedulerAdmissionKey(origin.ProviderNamespace, origin.RepoRoot, origin.WorkKey, origin.OccurrenceID)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: foreign, AdmissionKey: origin.AdmissionKey, Executor: "engine"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	outcome, err := prepared.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if envelope.LifecycleBinding == nil {
		t.Fatal("ordinary real admission was not observed")
	}
	p := daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: origin, Target: &daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: *envelope.LifecycleBinding, Handle: *envelope.LifecycleHandle, ExpectedProviderNamespace: envelope.ExpectedDedupNamespaceID}, EffectID: "cross-origin-cancel"}
	p.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = schedulerProjectionRegistry(t, f).HandleRequest(t.Context(), "cross-origin", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw); err == nil {
		t.Fatal("scheduler cancellation adopted an ordinary pool run")
	}
	if handled, e := dispatch.NewService(deps).CancelSchedulerTask(t.Context(), foreign); e != nil || handled {
		t.Fatalf("ordinary run misclassified as scheduler target: handled=%v error=%v", handled, e)
	}
	got, e := schedulerPolicyReconcile(t, f, selected, outcome.RunID)
	if e != nil || len(got.Observations) != 0 {
		t.Fatalf("scheduler projection included ordinary run: %+v %v", got, e)
	}
	var status string
	if err = f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", outcome.RunID).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("cross-origin cancellation changed ordinary row: %s %v", status, err)
	}
	f.assertLifecycle(t, foreign, model.TaskStatusTodo, "")
	f.assertLifecycle(t, selected.Grant.Item.Key, model.TaskStatusClaimed, "daemon")
}

func TestSchedulerProducer_ForeignHoldPolicy(t *testing.T) {
	for _, kind := range []string{"manual_claim", "submission_reservation"} {
		t.Run(kind, func(t *testing.T) {
			f := newRedispatchFixture(t)
			held, err := f.taskSvc.Create(t.Context(), model.CreateTask{ProjectID: f.projectID, ReleaseID: f.releaseID, Title: "foreign high priority", Status: "todo", Priority: "critical"}, activeReleaseFixtureApproval())
			if err != nil {
				t.Fatal(err)
			}
			next := f.createTask(t, "unrelated eligible canary")
			p := schedulerProducerLeaseRequest(t, f, "foreign-hold-policy", "acquire")
			if kind == "manual_claim" {
				if _, err = f.taskSvc.Claim(t.Context(), held.ID, "manual-owner"); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err = f.store.ReserveDispatchSession(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "foreign-policy-reservation", ExpectedProviderNamespace: p.ProviderNamespace, Begin: daemonproto.DispatchSessionBegin{TaskID: held.ID, RepoRoot: p.RepoRoot, AgentID: "foreign-owner", ExecutionSource: "enqueue", Metadata: map[string]string{}}}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := f.store.GetTask(t.Context(), held.ID)
			if err != nil {
				t.Fatal(err)
			}
			got := schedulerProducerLeaseCall(t, f, p)
			if got.Grant == nil || got.Grant.Item.Key != next {
				t.Fatalf("foreign hold stolen or starved unrelated work: %+v", got)
			}
			after, err := f.store.GetTask(t.Context(), held.ID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("foreign holder changed: before=%+v after=%+v error=%v", before, after, err)
			}
		})
	}
}
