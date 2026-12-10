package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

const schedulerCursorWorkflow = `process: {name: scheduler-cursor}
initial: in_progress
states:
 - {name: todo, executor_action: execute}
 - {name: in_progress, executor_action: execute}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: todo, to: [completed]}
 - {from: in_progress, to: [todo, completed]}
gate_bindings: []
gates: {}
`

func TestSchedulerProducer_PreclaimPolicyCursor(t *testing.T) {
	for _, variant := range []string{"captured_status", "wrong_occurrence", "wrong_acquisition", "changed_task", "wrong_key"} {
		t.Run(variant, func(t *testing.T) {
			f, deps, selected := schedulerServiceFixture(t, nil)
			root := deps.ProjectRoot
			if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(schedulerCursorWorkflow), 0600); err != nil {
				t.Fatal(err)
			}
			plugin, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			b, err := newDaemonDispatchMCPBackend(plugin)
			if err != nil {
				t.Fatal(err)
			}
			selection := daemonproto.SchedulerDispatchSelection{Origin: daemonproto.SchedulerDispatchOrigin{ProviderNamespace: selected.ProviderNamespace, RepoRoot: root, WorkKey: selected.Grant.Item.Key, OccurrenceID: selected.OccurrenceID, AdmissionKey: selected.AdmissionKey}, Source: selected.Grant.Acquisition}
			if variant == "wrong_occurrence" {
				selection.Origin.OccurrenceID = "different-occurrence"
			}
			if variant == "wrong_acquisition" {
				selection.Source.AcquisitionID = "different-acquisition"
			}
			if variant == "wrong_key" {
				selection.Origin.AdmissionKey = "scheduler:v1:" + strings.Repeat("a", 64)
			}
			if variant == "changed_task" {
				selection.Origin.WorkKey = "different-task"
			}
			raw, err := json.Marshal(map[string]any{"task_id": selected.Grant.Item.Key, "status": "claimed"})
			if err != nil {
				t.Fatal(err)
			}
			data, err := scopedPolicyTestCall(context.Background(), b, selection, daemonproto.MethodWorkflowStartState, raw)
			if variant != "captured_status" {
				if err == nil {
					t.Fatalf("foreign selection read preclaim cursor: %s", data)
				}
				return
			}
			if err != nil {
				t.Fatalf("exact selection cannot read persisted policy cursor: %v", err)
			}
			var out daemonproto.WorkflowStartStateResult
			if err = json.Unmarshal(data, &out); err != nil {
				t.Fatal(err)
			}
			if out.StartState != "todo" || out.Source != daemonproto.WorkflowStartSourceStatusMatch {
				t.Fatalf("claim overwrote preclaim policy: %+v", out)
			}
			var payload daemon.HydratedWorkPayload
			if err = json.Unmarshal(selected.Grant.Item.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Quest == nil || payload.Quest.Task.Status != "todo" {
				t.Fatalf("v2 hydration lost preclaim cursor: %+v", payload.Quest)
			}
			f.assertLifecycle(t, selected.Grant.Item.Key, "claimed", "daemon")
		})
	}
}

func TestSchedulerProducer_LatestAcceptancePolicy(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, nil)
	running := "in_progress"
	if _, err := f.store.UpdateRelease(t.Context(), f.releaseID, model.UpdateRelease{Status: &running}); err != nil {
		t.Fatal(err)
	}
	prepared, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	planned := "planned"
	if _, err = f.store.UpdateRelease(t.Context(), f.releaseID, model.UpdateRelease{Status: &planned}); err != nil {
		t.Fatal(err)
	}
	out, err := prepared.Submit(t.Context())
	if err == nil || out.SubmissionOutcome != dispatch.SubmissionRejected {
		t.Fatalf("changed release policy accepted: outcome=%+v error=%v", out, err)
	}
	var count int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", selected.Grant.Item.Key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("policy refusal published %d queue rows", count)
	}
	f.assertLifecycle(t, selected.Grant.Item.Key, "todo", "")
}

func TestSchedulerProducer_AcceptedPolicyReplay(t *testing.T) {
	var sent json.RawMessage
	f, deps, selected := schedulerServiceFixture(t, func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if method == hostproto.MethodEnqueue {
			sent = append(json.RawMessage(nil), raw...)
		}
		return next(ctx, method, raw)
	})
	prepared, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	first, err := prepared.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) == 0 {
		t.Fatal("real acceptance was not observed")
	}
	planned := "planned"
	if _, err = f.store.UpdateRelease(t.Context(), f.releaseID, model.UpdateRelease{Status: &planned}); err != nil {
		t.Fatal(err)
	}
	// The exact retained acceptance must win before today's changed policy or a
	// missing new-admission callback. This is an actual provider replay.
	replay, err := f.store.SubmitDispatch(t.Context(), sent)
	if err != nil || replay.RunAdmission.RunID != first.RunID {
		t.Fatalf("historical acceptance rechecked mutable policy: %+v %v", replay, err)
	}
	var count int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", selected.Grant.Item.Key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("replay rows=%d", count)
	}
}

func TestSchedulerProducer_PreclaimPrerequisites(t *testing.T) {
	f := newRedispatchFixture(t)
	running := "in_progress"
	if _, err := f.store.UpdateRelease(t.Context(), f.releaseID, model.UpdateRelease{Status: &running}); err != nil {
		t.Fatal(err)
	}
	taskID := f.createTask(t, "captured design-stage policy")
	task, err := f.store.GetTask(t.Context(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	root := f.store.WorkflowProjectRoot()
	if err = os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	definition := strings.Replace(schedulerCursorWorkflow, "name: todo, executor_action: execute", "name: todo, executor_action: design, claimable: true", 1)
	if err = os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	selected := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "preclaim-prerequisite", "acquire"))
	if selected.Grant == nil || selected.Grant.Item.Key != task.ID {
		t.Fatalf("design frontier not selected: %+v", selected)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	b, err := newDaemonDispatchMCPBackend(plugin)
	if err != nil {
		t.Fatal(err)
	}
	selection := daemonproto.SchedulerDispatchSelection{Origin: daemonproto.SchedulerDispatchOrigin{ProviderNamespace: selected.ProviderNamespace, RepoRoot: root, WorkKey: task.ID, OccurrenceID: selected.OccurrenceID, AdmissionKey: selected.AdmissionKey}, Source: selected.Grant.Acquisition}
	raw, err := json.Marshal(daemon.PrerequisiteCheckParams{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	data, err := scopedPolicyTestCall(t.Context(), b, selection, daemon.MethodPrerequisiteCheck, raw)
	if err != nil {
		t.Fatal(err)
	}
	var out daemon.PrerequisiteCheckResult
	if err = json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if !out.MayBegin || len(out.RequiredPrimers) != 1 || out.RequiredPrimers[0].Type != "design" || out.RequiredPrimers[0].State != "approved" {
		t.Fatalf("claim erased captured design policy: %+v", out)
	}
	f.assertLifecycle(t, task.ID, "claimed", "daemon")
}

func scopedPolicyTestCall(ctx context.Context, b *daemonDispatchMCPBackend, selection daemonproto.SchedulerDispatchSelection, kind string, parameters json.RawMessage) (json.RawMessage, error) {
	request := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selection.Origin.ProviderNamespace, RepoRoot: selection.Origin.RepoRoot, Limit: 1, Policy: &daemonproto.SchedulerDispatchPolicyRequest{Selection: selection, Kind: kind, Parameters: parameters}}
	raw, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	scheduler := &daemonSchedulerBackend{store: b.store, policy: b}
	raw, err = scheduler.handleSchedulerDispatchReconcile(ctx, raw)
	if err != nil {
		return nil, err
	}
	decoded, err := daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerDispatchReconcile, request, raw)
	if err != nil {
		return nil, err
	}
	return decoded.(daemonproto.SchedulerDispatchReconcileResult).Policy.Result, nil
}
