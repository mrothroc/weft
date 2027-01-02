package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/sdlc-contract/workflowstate"
)

type localWorkflowAdapter struct{}

func (localWorkflowAdapter) WorkflowStateCapabilities() workflowstate.Capabilities {
	return workflowstate.FullCapabilities()
}

func (localWorkflowAdapter) Observe(ct workflowstate.ConformanceT, s workflowstate.Scenario) workflowstate.Observation {
	t := ct.(workflowConformanceT).T
	if len(s.Operations) > 0 {
		switch s.Operations[0].Kind {
		case "complete":
			return observeCompletion(t, s)
		case "claim":
			return observeReleaseAdmission(t, s)
		}
	}
	h := startDaemonStdioSession(t, registerWorkflowConformance)
	id, actor, dependencies, approval := seedWorkflowConformance(t, h, s)
	var binding daemonproto.WorkerExecutionBinding
	var acquisition *daemonproto.SchedulerAcquisition
	lifecycle := false
	for _, op := range s.Operations {
		if op.Producer == "lifecycle" {
			lifecycle = true
		}
	}
	if lifecycle {
		// Seeding established the corpus's starting claim. Issue its scheduler
		// epoch through the real provider writer without changing that state.
		a, _, err := h.store.GrantSchedulerAcquisition(t.Context(), id, h.root, actor, time.Hour, time.Now, func(storage.Store) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		acquisition = &a
	} else if s.Operations[0].Producer != "adhoc_review_crash" {
		binding = bindWorkflowConformance(t, h, id)
	}
	if s.Definition.Inline != nil {
		for _, dependency := range dependencies {
			prepareConformanceWork(t, h.taskSvc, dependency)
		}
		writeProjectProcessFile(t, h.root, workflowDefinitionYAML(t, s.Definition))
	}
	counted := &workflowConformanceReads{SQLiteStore: h.store}
	definitions := service.NewWorkflowProcessDefinitionLookup(h.store, h.root)
	storageEvaluator := runtimeinit.NewTaskPreconditionEvaluator(counted, definitions)
	executionEvaluator := runtimeinit.NewExecutionPreconditionEvaluator(counted)
	var selections workflowstate.Counts
	svc := service.NewTaskService(service.DepsFromFullStore(h.store),
		service.WithWorkflowStateDefinitions(definitions),
		service.WithPreconditionEvaluator(func(ctx context.Context, task *model.Task, from, to model.TaskStatus) error {
			selections.Storage++
			return storageEvaluator(ctx, task, from, to)
		}),
		service.WithExecutionPreconditionEvaluator(func(ctx context.Context, task *model.Task, def *process.ProcessDefinition, from, to string) error {
			selections.Execution++
			return executionEvaluator(ctx, task, def, from, to)
		}))
	var observation workflowstate.Observation
	for _, op := range s.Operations {
		selections = workflowstate.Counts{}
		counted.release, counted.design = 0, 0
		var r workflowstate.Result
		if op.Kind == "complete_dependency" {
			for label, dependency := range dependencies {
				if op.DependencyID != "*" && op.DependencyID != label {
					continue
				}
				if s.Definition.Inline == nil {
					prepareConformanceWork(t, h.taskSvc, dependency)
				}
				if _, err := h.taskSvc.TransitionTask(context.Background(), dependency, service.TaskTransitionCommand{Status: model.TaskStatusCompleted, Force: true, Reason: "prerequisite completes"}); err != nil {
					t.Fatal(err)
				}
			}
		} else {
			r = observeWorkflowOperation(t, h, svc, id, actor, op, binding, acquisition, approval)
		}
		if r.Code != "" && strings.Contains(r.Message, "blocking task ids") {
			for label, dependency := range dependencies {
				row, err := h.store.GetTask(context.Background(), dependency)
				if err != nil {
					t.Fatal(err)
				}
				if row.Status != model.TaskStatusCompleted && !strings.Contains(r.Message, dependency) {
					t.Fatalf("diagnostic lacks actual unfinished blocker %s: %s", dependency, r.Message)
				}
				r.Message = strings.ReplaceAll(r.Message, dependency, label)
			}
		}
		r.Counts = selections
		r.Counts.Release, r.Counts.Design = counted.release, counted.design
		row, err := h.store.GetTask(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		r.Status, r.Owner = string(row.Status), row.ClaimedBy
		if r.Owner != "" && r.Owner == actor {
			r.Owner = "owner"
		}
		observation.Steps = append(observation.Steps, r)
	}
	return observation
}

func registerWorkflowConformance(r *pluginserver.Registry, p *weftlocal.Plugin) ([]string, error) {
	dispatch, err := pluginserver.RegisterDaemonDispatchMCPHandlers(r, p)
	if err != nil {
		return nil, err
	}
	lifecycle, err := pluginserver.RegisterDaemonLifecycleHandlers(r, p)
	if err != nil {
		return nil, err
	}
	scheduler, err := pluginserver.RegisterDaemonSchedulerHandlers(r, p)
	if err != nil {
		return nil, err
	}
	return pluginserver.MergeComponents(pluginserver.MergeComponents(pluginserver.MergeComponents(dispatch, lifecycle), scheduler), pluginserver.RegisterDaemonWorkerHandlers(r, p)), nil
}

func seedWorkflowConformance(t *testing.T, h daemonStdioSession, s workflowstate.Scenario) (string, string, map[string]string, *model.DesignAttestation) {
	t.Helper()
	ctx := context.Background()
	actor := "owner"
	for _, op := range s.Operations {
		switch op.Producer {
		case "worker":
			actor = servertest.WorkerID
		case "lifecycle":
			actor = "daemon"
		}
	}
	project, err := h.projSvc.Create(ctx, model.CreateProject{Name: "workflow conformance", ProcessName: s.RequestedProcess})
	if err != nil {
		t.Fatal(err)
	}
	release, err := h.relSvc.Create(ctx, model.CreateRelease{ProjectID: project.ID, Name: "fixture", Status: s.ReleaseStatus})
	if err != nil {
		t.Fatal(err)
	}
	needsHistory := s.DesignHistory
	initial := s.InitialStatus
	if needsHistory {
		initial = "todo"
	}
	if initial == "completed" {
		initial = "reviewing"
	}
	row, err := h.taskSvc.Create(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "workflow conformance", Status: initial, NeedsDesign: s.AuditedClear}, activeReleaseFixtureApproval(s.ReleaseStatus))
	if err != nil {
		t.Fatal(err)
	}
	if needsHistory {
		if _, err := h.taskSvc.TransitionTask(ctx, row.ID, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Reason: "requires design"}); err != nil {
			t.Fatal(err)
		}
	}
	var approval *model.DesignAttestation
	for _, op := range s.Operations {
		if op.Kind != "approve" {
			continue
		}
		// Produce genuine evidence before workflow/lease binding. The corpus
		// models its later arrival; hide only that saved row until the operation.
		base := service.NewTaskService(service.DepsFromFullStore(h.store))
		if err := attestWorkerDesign(t, h.store, base, row.ID, actor); err != nil {
			t.Fatal(err)
		}
		design, err := h.store.GetDesignByTaskID(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		approval, err = h.store.GetLatestDesignAttestation(ctx, design.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.DB().Exec(`DELETE FROM design_review_attestations WHERE id=?`, approval.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := base.TransitionTask(ctx, row.ID, service.TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Force: true, Reason: "restore conformance design origin"}); err != nil {
			t.Fatal(err)
		}
		break
	}
	if s.InitialStatus == "completed" {
		prepareConformanceWork(t, h.taskSvc, row.ID)
		if _, err := h.taskSvc.TransitionTask(ctx, row.ID, service.TaskTransitionCommand{Status: model.TaskStatusCompleted, Reason: "terminal fixture", Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	if s.AuditedClear {
		if _, err := h.taskSvc.TransitionTask(ctx, row.ID, service.TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "clear fixture", DesignClear: &service.TaskDesignClear{Actor: "operator", Reason: "handoff authorised"}}); err != nil {
			t.Fatal(err)
		}
		rows, err := h.store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: row.ID})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, event := range rows {
			if event.FromStatus == "needs_design" && event.ToStatus == "todo" && event.ChangedBy == "operator" {
				found = true
			}
		}
		if !found {
			t.Fatal("audited-clear fixture failed to persist its history")
		}
	}
	dependencies := seedWorkflowDependencies(t, h, row.ID, s.Dependencies)
	if s.Claimed {
		if err := setFixtureReleaseStatus(t, h.store, release.ID, "in_progress"); err != nil {
			t.Fatal(err)
		}
		if _, err := h.taskSvc.Claim(ctx, row.ID, actor); err != nil {
			t.Fatal(err)
		}
		if err := setFixtureReleaseStatus(t, h.store, release.ID, release.Status); err != nil {
			t.Fatal(err)
		}
	}
	return row.ID, actor, dependencies, approval
}

func prepareConformanceWork(t *testing.T, svc *service.TaskService, id string) {
	t.Helper()
	if _, err := svc.TransitionTask(t.Context(), id, service.TaskTransitionCommand{
		Status: model.TaskStatusClaimed, ClaimedBy: "fixture-owner", Force: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TransitionTask(t.Context(), id, service.TaskTransitionCommand{
		Status: model.TaskStatusInProgress,
	}); err != nil {
		t.Fatal(err)
	}
}

func setFixtureReleaseStatus(t *testing.T, store *sqlite.SQLiteStore, id, status string) error {
	if status == "" {
		return nil
	}
	_, err := store.UpdateRelease(t.Context(), id, model.UpdateRelease{Status: &status})
	return err
}

func observeWorkflowOperation(t *testing.T, h daemonStdioSession, svc *service.TaskService, id, actor string, op workflowstate.Operation, binding daemonproto.WorkerExecutionBinding, acquisition *daemonproto.SchedulerAcquisition, approval *model.DesignAttestation) workflowstate.Result {
	t.Helper()
	ctx := context.Background()
	switch op.Kind {
	case "approve":
		if approval == nil {
			t.Fatal("missing pre-work attestation bundle")
		}
		err := h.store.WithDesignAttestationTx(ctx, func(tx storage.Store) error {
			_, err := tx.(storage.DesignAttestationWriter).CreateDesignAttestation(ctx, *approval)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return workflowstate.Result{}
	case "transition":
		_, err := svc.TransitionTask(ctx, id, service.TaskTransitionCommand{Status: model.TaskStatus(op.State), Reason: "conformance direct guarded transition"})
		return workflowServiceResult(t, err)
	case "entry":
		if op.Producer == "service" {
			if !op.From.Present || op.From.Value == nil {
				t.Fatal("service fixture requires a string from")
			}
			return workflowServiceResult(t, svc.EnterWorkflowState(ctx, id, actor, *op.From.Value, op.State))
		}
		params := map[string]any{"state": op.State}
		if op.From.Present {
			params["from"] = op.From.Value
		}
		method := "worker_workflow_state"
		if op.Producer == "lifecycle" {
			if acquisition == nil {
				t.Fatal("lifecycle corpus lacks captured scheduler authority")
			}
			// Build a valid digest envelope, then retain the corpus's exact
			// missing/null from shape in the deliberately invalid wire command.
			from := ""
			if op.From.Value != nil {
				from = *op.From.Value
			}
			command := daemonproto.SchedulerLifecycleCommand{Kind: "workflow_state", State: &op.State, From: &from}
			request := h.schedulerRequest(*acquisition, command)
			raw, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err = json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			// Keep missing and explicit null distinct in the real wire request.
			wireCommand := map[string]any{"kind": "workflow_state", "state": op.State}
			if op.From.Present {
				wireCommand["from"] = op.From.Value
			}
			wire["command"] = wireCommand
			response := h.Call(daemonproto.MethodSchedulerLifecycleApply, wire)
			result := workflowWireResult(response)
			if response.Error == nil {
				receipt, err := daemonproto.DecodeSchedulerLifecycleApplyResult(response.Result)
				if err != nil || receipt.Receipt.State == nil {
					t.Fatal("missing state receipt", err)
				}
				result.Echo = *receipt.Receipt.State
			}
			return result
		}
		params["lease_token"] = binding.Lease.Token
		params["execution_id"] = binding.ExecutionID
		params["lease"] = binding.Lease
		response := h.Call(method, params)
		result := workflowWireResult(response)
		if response.Error == nil {
			var echo daemonproto.WorkflowStateResult
			if err := json.Unmarshal(response.Result, &echo); err != nil {
				t.Fatal(err)
			}
			result.Echo = echo.State
		}
		return result
	case "progress":
		if op.Producer == "lifecycle" {
			if acquisition == nil {
				t.Fatal("progress corpus lacks captured scheduler authority")
			}
			return workflowWireResult(h.schedulerResponse(*acquisition, daemonproto.SchedulerLifecycleCommand{Kind: "progress", Percentage: schedulerWirePtr(10), Notes: schedulerWirePtr("ordinary progress")}))
		}
		if op.Producer != "worker" {
			_, err := svc.LogProgress(ctx, id, actor, 10, "ordinary progress")
			return workflowServiceResult(t, err)
		}
		return workflowWireResult(h.Call("worker_progress", map[string]any{"lease_token": binding.Lease.Token, "execution_id": binding.ExecutionID, "lease": binding.Lease, "percentage": 10, "message": "ordinary progress"}))
	case "start":
		params := daemonproto.WorkflowStartStateParams{TaskID: id, Status: &op.Status, RecordedState: op.RecordedState}
		if op.Producer == "adhoc_review_crash" {
			seedReviewCrash(t, h, id)
			params.AdhocEntryVersion = daemonproto.AdhocEntryVersion
			params.StageRecoveryVersion = 1
		}
		response := h.Call(daemonproto.MethodWorkflowStartState, params)
		result := workflowWireResult(response)
		if response.Error == nil {
			var mapped daemonproto.WorkflowStartStateResult
			if err := json.Unmarshal(response.Result, &mapped); err != nil {
				t.Fatal(err)
			}
			result.StartState, result.Source, result.ProcessName = mapped.StartState, mapped.Source, mapped.ProcessName
		}
		return result
	default:
		t.Fatalf("unknown operation %q", op.Kind)
		return workflowstate.Result{}
	}
}

func workflowServiceResult(t *testing.T, err error) workflowstate.Result {
	t.Helper()
	if err == nil {
		return workflowstate.Result{}
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("unexpected service error: %v", err)
	}
	return workflowstate.Result{Code: "INVALID", Message: err.Error()}
}

func workflowWireResult(response transport.Response) workflowstate.Result {
	if response.Error == nil {
		return workflowstate.Result{}
	}
	err := response.Error
	kind, _ := err.Details[daemonproto.ErrorKindDetailKey].(string)
	reason, _ := err.Details[daemonproto.DeclineReasonDetailKey].(string)
	return workflowstate.Result{Code: err.Code, Message: err.Message, ErrorKind: kind, Reason: reason}
}

// Only evaluators receive this decorator; setup and observation reads do not
// inflate predicate counts. Every read delegates to the real SQLite store.
type workflowConformanceReads struct {
	*sqlite.SQLiteStore
	release, design int
}

func (s *workflowConformanceReads) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	s.release++
	return s.SQLiteStore.GetRelease(ctx, id)
}
func (s *workflowConformanceReads) ListStatusTransitions(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	s.design++
	return s.SQLiteStore.ListStatusTransitions(ctx, filter)
}

func workflowDefinitionYAML(t *testing.T, ref workflowstate.DefinitionRef) string {
	t.Helper()
	if ref.ProjectCopy != nil {
		return canonicalCompletionCopy(t, ref.ProjectCopy)
	}
	if ref.Inline == nil {
		t.Fatal("missing fixture definition")
	}
	d := ref.Inline
	states := make([]map[string]any, 0, len(d.States))
	for _, s := range d.States {
		states = append(states, map[string]any{"name": s.Name, "executor_action": s.ExecutorAction, "claimable": s.Claimable, "claim_target": s.ClaimTarget, "terminal": s.Terminal, "terminal_kind": s.TerminalKind, "terminal_order": s.TerminalOrder})
		if s.StatusProjection != "" {
			states[len(states)-1]["status_projection"] = s.StatusProjection
		}
	}
	transitions := make([]map[string]any, 0, len(d.Transitions))
	for _, edge := range d.Transitions {
		transitions = append(transitions, map[string]any{"from": edge.From, "to": edge.To})
	}
	bindings := make([]map[string]any, 0, len(d.Preconditions))
	for _, b := range d.Preconditions {
		bindings = append(bindings, map[string]any{"transition": map[string]string{"from": b.From, "to": b.To}, "check": b.Check})
	}
	body, err := yaml.Marshal(map[string]any{"process": map[string]string{"name": d.Name}, "initial": d.Initial, "states": states, "transitions": transitions, "universal_transitions": d.UniversalTransitions, "preconditions": bindings})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ParseValidatedProcess(body, fmt.Sprintf("conformance definition %s", d.Name)); err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// Give contract fixtures a real row/capture without changing their lifecycle
// initial condition. Negative task-state cases intentionally start from a
// synthetic live queue grant; no production routing policy is relaxed.
func bindWorkflowConformance(t *testing.T, h daemonStdioSession, id string) daemonproto.WorkerExecutionBinding {
	t.Helper()
	servertest.MustResultBytes(t, h.Call("worker_register", hostproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: servertest.WorkerID, Labels: map[string]string{"project_root": h.root}}}))
	var status string
	if err := h.store.DB().QueryRow(`SELECT status FROM tasks WHERE id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB().Exec(`UPDATE tasks SET status='todo' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(h.store.DB(), servertest.WorkerID, h.root, []string{"codex", "engine"})
	if err := leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: id, ProjectRoot: h.root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	raw := servertest.MustResultBytes(t, h.Call("worker_lease", daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: hostproto.RunContractVersion}))
	if _, err := h.store.DB().Exec(`UPDATE tasks SET status=? WHERE id=?`, status, id); err != nil {
		t.Fatal(err)
	}
	var lease daemonproto.WorkerLeaseResult
	if err := json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	return daemonproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
}

func seedWorkflowDependencies(t *testing.T, h daemonStdioSession, id string, fixtures []workflowstate.Dependency) map[string]string {
	t.Helper()
	ids := map[string]string{}
	ctx := context.Background()
	dependent, err := h.store.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		row, err := h.taskSvc.Create(ctx, model.CreateTask{ProjectID: dependent.ProjectID, Title: fixture.ID, Status: "todo"})
		if err != nil {
			t.Fatal(err)
		}
		if fixture.Status != "todo" {
			if _, err := h.taskSvc.TransitionTask(ctx, row.ID, service.TaskTransitionCommand{Status: model.TaskStatus(fixture.Status), Force: true, Reason: "dependency fixture"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: id, DependsOnTaskID: row.ID}); err != nil {
			t.Fatal(err)
		}
		ids[fixture.ID] = row.ID
	}
	return ids
}

type dependencyStorageRegistrar map[string]embeddedstorage.HandlerFunc

func (r dependencyStorageRegistrar) RegisterHandler(component, method string, fn embeddedstorage.HandlerFunc) error {
	r[component+"/"+method] = fn
	return nil
}

func TestDependencyWireOverrides(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"redispatch", "raw_storage"} {
		t.Run(path, func(t *testing.T) {
			h := startDaemonStdioSession(t, registerWorkflowConformance)
			id, _, _, _ := seedWorkflowConformance(t, h, workflowstate.Scenario{InitialStatus: "todo", ReleaseStatus: "in_progress", Claimed: true})
			seedWorkflowDependencies(t, h, id, []workflowstate.Dependency{{ID: "prerequisite", Status: "todo"}})
			if path == "redispatch" {
				response := h.Call("task_reopen_for_redispatch", map[string]any{"task_id": id, "claimant": "owner", "reason": "coordinator override"})
				if response.Error == nil || response.Error.Code != "METHOD_NOT_SUPPORTED" {
					t.Fatalf("retired redispatch override: %+v", response.Error)
				}
				row, e := h.store.GetTask(t.Context(), id)
				if e != nil || row.Status == model.TaskStatusInProgress {
					t.Fatalf("retired override changed task: %v", e)
				}
				return
			} else {
				reg := dependencyStorageRegistrar{}
				if err := embeddedstorage.RegisterBuiltinStorageOnRegistrar(reg, h.store); err != nil {
					t.Fatal(err)
				}
				row, err := h.store.GetTask(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				params, err := json.Marshal(map[string]any{"entity": "tasks", "id": id, "body": map[string]any{"status": "in_progress", "expected_updated_at": row.UpdatedAt}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := reg["storage/update_lifecycle"](context.Background(), params); err != nil {
					t.Fatal(err)
				}
			}
			row, err := h.store.GetTask(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if row.Status != model.TaskStatusInProgress {
				t.Fatalf("override did not enter work: %s", row.Status)
			}
		})
	}
}
