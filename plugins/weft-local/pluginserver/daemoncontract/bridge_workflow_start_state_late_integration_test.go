package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	receiptadapter "wefthq.dev/weft/internal/testutil/receiptprovider/adapter"
	"wefthq.dev/weft/plugins/weft-local/internal/service"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

func TestDaemonWorkflowStartState_LateStageDeclined(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusVerified, model.TaskStatusReviewing} {
		t.Run(string(status), func(t *testing.T) {
			h := newDispatchMCPTestHarness(t)
			id := h.seedTask(t, string(status), status)
			name := string(status)
			resp := h.Call(daemonproto.MethodWorkflowStartState, daemonproto.WorkflowStartStateParams{TaskID: id, Status: &name})
			assertLateEntryStatusUnchanged(t, h, id, status)
			if resp.Error == nil {
				t.Fatalf("expected late-stage decline for %s; got mapped start state: %s", status, resp.Result)
			}
			if resp.Error.Code != daemonproto.CodeWorkflowStartDeclined || resp.Error.Details[daemonproto.ErrorKindDetailKey] != daemonproto.ErrorKindWorkflowStartDeclined || resp.Error.Details[daemonproto.DeclineReasonDetailKey] != daemonproto.DeclineReasonNoReachableEntry {
				t.Errorf("unexpected decline classification: %+v", resp.Error)
			}
			for _, want := range []string{fmt.Sprintf("task status %q", status), fmt.Sprintf("state %q", status), model.TaskProcessName} {
				if !strings.Contains(resp.Error.Message, want) {
					t.Errorf("decline %q missing %q", resp.Error.Message, want)
				}
			}
			if len(resp.Result) != 0 {
				t.Errorf("decline has a mapped result: %s", resp.Result)
			}
		})
	}
}

func assertLateEntryStatusUnchanged(t *testing.T, h *dispatchMCPTestHarness, id string, status model.TaskStatus) {
	t.Helper()
	row, err := h.taskSvc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != status {
		t.Errorf("storage status = %q, want unchanged %q", row.Status, status)
	}
}

// The resolver delegates to the production stdio handler; it does not classify entries.
type lateEntryResolver struct {
	h     *dispatchMCPTestHarness
	calls int
}

func (r *lateEntryResolver) ResolveWorkflowStartState(_ context.Context, p mcp.WorkflowStartStateRequest) (mcp.WorkflowStartStateAnswer, error) {
	r.calls++
	resp := r.h.Call(daemonproto.MethodWorkflowStartState, daemonproto.WorkflowStartStateParams{TaskID: p.TaskID, Status: p.Status, RecordedState: p.RecordedState})
	if resp.Error != nil {
		return mcp.WorkflowStartStateAnswer{}, resp.Error
	}
	var result daemonproto.WorkflowStartStateResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return mcp.WorkflowStartStateAnswer{}, err
	}
	return mcp.WorkflowStartStateAnswer{StartState: result.StartState, Source: result.Source, ProcessName: result.ProcessName}, nil
}

type lateEntryQueue struct {
	*receiptadapter.Adapter
	calls   int
	request mcp.EnqueueRequest
}

func (q *lateEntryQueue) SubmitTask(_ context.Context, p mcp.EnqueueRequest) error {
	q.calls++
	q.request = p
	return nil
}

type lateEntryExecutor struct{}

func (lateEntryExecutor) Execute(context.Context, string, *executor.Quest) (<-chan executor.Event, error) {
	ch := make(chan executor.Event)
	close(ch)
	return ch, nil
}

// Read-only host ports use the same SQLite row as the plugin producer.
type lateEntryLifecycle struct{ h *dispatchMCPTestHarness }

func (l lateEntryLifecycle) Get(ctx context.Context, id string) (*mcp.DispatchTask, error) {
	row, err := l.h.taskSvc.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return &mcp.DispatchTask{ID: row.ID, Title: row.Title, Status: string(row.Status), ProjectID: row.ProjectID, ReleaseID: row.ReleaseID}, nil
}
func (l lateEntryLifecycle) Hydrate(ctx context.Context, args map[string]any) (*executor.Quest, error) {
	id, _ := args["task_id"].(string)
	row, err := l.h.taskSvc.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return &executor.Quest{Task: executor.TaskIdentity{ID: row.ID, Title: row.Title, Description: row.Description}}, nil
}
func (lateEntryLifecycle) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return model.TaskProcessName, nil
}
func (lateEntryLifecycle) ReopenForRedispatch(context.Context, string, string, string) error {
	return fmt.Errorf("unexpected reopen")
}
func (lateEntryLifecycle) RestoreEscalated(context.Context, string, string) error {
	return fmt.Errorf("unexpected restore")
}
func (lateEntryLifecycle) EscalatedState() string { return string(model.TaskStatusEscalated) }

// capableLateEntryQueue attests pool staged execution, RunState and artifact
// hooks, as the local provider does.
type capableLateEntryQueue struct{ *lateEntryQueue }

func (capableLateEntryQueue) ValidateExecutionContract(_ context.Context, r mcp.EnqueueRequest) error {
	return dispatch.ValidatePoolExecutionSupport(r, 1, 1, 1)
}

func lateEntryEnqueue(t *testing.T, h *dispatchMCPTestHarness, id string, artifactRefusal ...bool) (*gomcp.CallToolResult, *lateEntryQueue, *lateEntryResolver) {
	t.Helper()
	return lateEntryEnqueueWith(t, h, id, false, artifactRefusal...)
}

func lateEntryEnqueueWith(t *testing.T, h *dispatchMCPTestHarness, id string, capable bool, artifactRefusal ...bool) (*gomcp.CallToolResult, *lateEntryQueue, *lateEntryResolver) {
	t.Helper()
	reg := executor.NewExecutorRegistry()
	reg.RegisterAdapter("entry-test", func(executor.ExecutorConfig) (executor.Executor, error) { return lateEntryExecutor{}, nil })
	if err := reg.LoadFromConfig([]executor.ExecutorConfig{{Name: "entry-test", Adapter: "entry-test", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	bundled, err := workflows.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	if len(artifactRefusal) == 0 || !artifactRefusal[0] {
		bundled["software-engineering"] = stateGateFixtureWorkflow(bundled["software-engineering"])
	}
	resolver, err := process.NewProcessResolver(context.Background(), t.TempDir(), coreprocess.NewProcessProviderFromMap(bundled))
	if err != nil {
		t.Fatal(err)
	}
	ports := lateEntryLifecycle{h: h}
	deps := mcp.DispatchDeps{Hydrator: ports, Lifecycle: ports}
	queue := &lateEntryQueue{}
	queue.Adapter = receiptadapter.NewAdapter(queue.SubmitTask, nil, nil)
	var enqueuer mcp.TaskEnqueuer = queue
	if capable {
		enqueuer = capableLateEntryQueue{queue}
	}
	mapping := &lateEntryResolver{h: h}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(), LocalEnqueuer: enqueuer, DispatchDeps: &deps, ProcessResolver: resolver, WorkflowStartStateResolver: mapping,
		// This test isolates start-state admission; prerequisite production wiring has its own regression test.
		PrerequisitePolicy: func(context.Context, mcp.DispatchTask, bool) (mcp.PrerequisiteResult, error) {
			return mcp.PrerequisiteResult{MayBegin: true}, nil
		},
	})
	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = map[string]any{"action": "enqueue", "task_id": id, "workflow": model.TaskProcessName}
	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if mapping.calls != 1 {
		t.Fatalf("production mapping calls = %d, want %d; tool_error=%v; result=%+v", mapping.calls, 1, result.IsError, result)
	}
	return result, queue, mapping
}

func TestDaemonWorkflowStartState_LateStageEnqueueRefused(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusVerified, model.TaskStatusReviewing} {
		t.Run(string(status), func(t *testing.T) {
			h := newDispatchMCPTestHarness(t)
			id := h.seedTask(t, string(status), status)
			result, queue, _ := lateEntryEnqueue(t, h, id)
			assertLateEntryStatusUnchanged(t, h, id, status)
			if !result.IsError {
				t.Errorf("expected late-stage enqueue decline for %s; got success", status)
			}
			if queue.calls != 0 {
				t.Errorf("late-stage %s submitted %d leases, want zero", status, queue.calls)
			}
			text := result.Content[0].(gomcp.TextContent).Text
			if !strings.Contains(text, "workflow_start_state declined") || !strings.Contains(text, string(status)) {
				t.Errorf("caller diagnostic must name decline and status %q: %s", status, text)
			}
		})
	}
}

func TestDaemonWorkflowStartState_TerminalAndRecordedControls(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusCompleted, model.TaskStatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			h := newDispatchMCPTestHarness(t)
			seedStatus := status
			if status == model.TaskStatusCompleted {
				seedStatus = model.TaskStatusReviewing
			}
			id := h.seedTask(t, string(status), seedStatus)
			if status == model.TaskStatusCompleted {
				if _, err := h.taskSvc.TransitionTask(context.Background(), id, service.TaskTransitionCommand{
					Status: model.TaskStatusClaimed, ClaimedBy: "fixture", Force: true,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.taskSvc.TransitionTask(context.Background(), id, service.TaskTransitionCommand{Status: model.TaskStatusInProgress}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.taskSvc.TransitionTask(context.Background(), id, service.TaskTransitionCommand{Status: model.TaskStatusReviewing}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.taskSvc.TransitionTask(context.Background(), id, service.TaskTransitionCommand{Status: status, Reason: "terminal entry fixture"}); err != nil {
					t.Fatal(err)
				}
			}
			result, queue, _ := lateEntryEnqueue(t, h, id)
			assertLateEntryStatusUnchanged(t, h, id, status)
			if !result.IsError || queue.calls != 0 {
				t.Fatalf("terminal dispatch changed: error=%v submissions=%d", result.IsError, queue.calls)
			}
			text := result.Content[0].(gomcp.TextContent).Text
			if !strings.Contains(text, string(status)) || !strings.Contains(text, "terminal") {
				t.Errorf("terminal diagnostic: %s", text)
			}
		})
	}
	t.Run("recorded_late_entry", func(t *testing.T) {
		h := newDispatchMCPTestHarness(t)
		id := h.seedTask(t, "recorded", model.TaskStatusNeedsDesign)
		status, recorded := "needs_design", "reviewing"
		resp := h.Call(daemonproto.MethodWorkflowStartState, daemonproto.WorkflowStartStateParams{TaskID: id, Status: &status, RecordedState: &recorded})
		assertLateEntryStatusUnchanged(t, h, id, model.TaskStatusNeedsDesign)
		if resp.Error == nil || resp.Error.Code != daemonproto.CodeWorkflowStartDeclined {
			t.Fatalf("recorded late state not declined: %+v", resp)
		}
		for _, want := range []string{status, recorded, "non-work entry"} {
			if !strings.Contains(resp.Error.Message, want) {
				t.Errorf("decline %q missing %q", resp.Error.Message, want)
			}
		}
	})
}

// This accepting sink isolates mapping-to-prompt behavior. It is not evidence
// of storage lifecycle authorization during a daemon design run.
type acceptingEntryMappingReporter struct{ states []string }

func (r *acceptingEntryMappingReporter) EnterWorkflowState(_ context.Context, _ string, _ string, state string) error {
	r.states = append(r.states, state)
	return nil
}

func (acceptingEntryMappingReporter) AckTask(context.Context, string) error               { return nil }
func (acceptingEntryMappingReporter) Progress(context.Context, string, int, string) error { return nil }
func (acceptingEntryMappingReporter) Complete(context.Context, string, coreexecutor.RunResult) error {
	return errors.New("unexpected completion")
}
func (acceptingEntryMappingReporter) Fail(context.Context, string, string) error {
	return errors.New("unexpected failure report")
}
func (acceptingEntryMappingReporter) Escalate(context.Context, string, coreexecutor.EscalationEvent) error {
	return errors.New("unexpected escalation")
}

var errEntryEngineObserved = errors.New("first engine observed; stop before gates")

type entryPromptEngine struct{ specs []string }

func (e *entryPromptEngine) Execute(_ context.Context, lease coreexecutor.TaskLease, _ *coreexecutor.Workspace) (gate.StageOutput, error) {
	e.specs = append(e.specs, string(lease.TaskSpec))
	return gate.StageOutput{}, errEntryEngineObserved
}

type entryNoGates struct{}

func (entryNoGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return nil, errors.New("unexpected gate evaluation")
}

func TestDaemonWorkflowStartState_NeedsDesignRunsDesignPrompt(t *testing.T) {
	testEntryWorkRuns(t, model.TaskStatusNeedsDesign, "DESIGN stage")
}
func TestDaemonWorkflowStartState_ImplementationRuns(t *testing.T) {
	testEntryWorkRuns(t, model.TaskStatusInProgress, "")
}
func testEntryWorkRuns(t *testing.T, status model.TaskStatus, prompt string) {
	t.Helper()
	h := newDispatchMCPTestHarness(t)
	seedStatus := status
	if status == model.TaskStatusInProgress {
		seedStatus = model.TaskStatusTodo
	}
	id := h.seedTask(t, string(status), seedStatus)
	if status == model.TaskStatusInProgress {
		if _, err := h.taskSvc.Claim(context.Background(), id, "entry-test"); err != nil {
			t.Fatal(err)
		}
		if _, err := h.taskSvc.TransitionTask(context.Background(), id, service.TaskTransitionCommand{Status: status, Reason: "entry fixture"}); err != nil {
			t.Fatal(err)
		}
	}
	result, queue, _ := lateEntryEnqueue(t, h, id)
	if result.IsError || queue.calls != 1 {
		t.Fatalf("work entry refused: %+v; submissions=%d", result, queue.calls)
	}
	assertLateEntryStatusUnchanged(t, h, id, status)
	spec := queue.request.Workflow
	if spec == nil || spec.StartState != string(status) {
		t.Fatalf("wrong work cursor: %+v", spec)
	}
	def, err := coreprocess.ParseAndValidate([]byte(spec.ProcessYAML), spec.ProcessName)
	if err != nil {
		t.Fatal(err)
	}
	if def.Initial == spec.StartState {
		t.Fatal("fixture initial must differ from selected work entry")
	}
	eng := &entryPromptEngine{}
	reporter := &acceptingEntryMappingReporter{}
	runner := worker.NewWorkflowRunner(reporter, func(string) (coreexecutor.RuntimeEngine, error) { return eng, nil }, progressTestWorkspace{h.root}, entryNoGates{})
	lease := coreexecutor.TaskLease{TaskID: id, LeaseToken: "entry-test", RequiredEngine: "entry-test", TaskSpec: queue.request.TaskSpec, Workflow: &coreexecutor.WorkflowSpec{ProcessName: spec.ProcessName, ProcessYAML: spec.ProcessYAML, StartState: spec.StartState, TargetState: spec.TargetState}}
	err = runner.RunWorkflow(context.Background(), &lease)
	if !errors.Is(err, errEntryEngineObserved) {
		t.Fatalf("did not stop at first execution: %v", err)
	}
	if len(reporter.states) == 0 {
		t.Fatal("no workflow state entry recorded")
	}
	for _, state := range reporter.states {
		if state != spec.StartState {
			t.Errorf("entered state = %q, want mapped work entry %q", state, spec.StartState)
		}
	}
	assertLateEntryStatusUnchanged(t, h, id, status)
	if len(eng.specs) != 1 {
		t.Fatalf("engine executions = %d, want 1", len(eng.specs))
	}
	if prompt != "" && !strings.Contains(eng.specs[0], prompt) {
		t.Errorf("first execution missing %q: %s", prompt, eng.specs[0])
	}
	if status == model.TaskStatusInProgress && strings.Contains(eng.specs[0], "DESIGN stage") {
		t.Errorf("implementation received design prompt: %s", eng.specs[0])
	}
}

// Use the unmodified bundled definition: these controls distinguish a pool
// admission refusal from an engine-stage failure and keep ordinary work running.
func TestDaemonWorkflowStartState_StockArtifactPoolCorridor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, status := range []model.TaskStatus{model.TaskStatusTodo, model.TaskStatusReadyForImplementation, model.TaskStatusNeedsDesign, model.TaskStatusDesignReady} {
		t.Run(string(status), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			h := newDispatchMCPTestHarness(t)
			id := h.seedTask(t, string(status), status)
			// A provider without staged execution keeps the legacy contract: it
			// refuses an artifact-stage start and admits ordinary work.
			result, queue, _ := lateEntryEnqueue(t, h, id, true)
			engine := &entryPromptEngine{}
			factories := 0
			if status == model.TaskStatusNeedsDesign || status == model.TaskStatusDesignReady {
				if !result.IsError || queue.calls != 0 || !strings.Contains(fmt.Sprint(result), coreexecutor.ExecutionContractUnsupported) || !strings.Contains(fmt.Sprint(result), "state="+string(status)) {
					t.Fatalf("unsupported provider admitted the artifact start: %+v submissions=%d", result, queue.calls)
				}
				// No submitted lease exists from which an engine could be started.
				if factories != 0 || len(engine.specs) != 0 {
					t.Fatal("engine effect before admission")
				}
				assertLateEntryStatusUnchanged(t, h, id, status)
				// A provider serving pool artifact hooks admits the same mapped
				// start with the frozen v1 settings contract.
				h = newDispatchMCPTestHarness(t)
				id = h.seedTask(t, string(status), status)
				result, queue, _ = lateEntryEnqueueWith(t, h, id, true, true)
				if result.IsError || queue.calls != 1 || queue.request.Workflow == nil || queue.request.Workflow.StartState != string(status) || queue.request.Contract.ExecutionSettingsVersion != coreexecutor.ExecutionSettingsVersion {
					t.Fatalf("capable provider did not admit the artifact start: %+v submissions=%d request=%+v", result, queue.calls, queue.request)
				}
				return
			}
			if result.IsError || queue.calls != 1 {
				t.Fatalf("ordinary pool work refused: %+v submissions=%d", result, queue.calls)
			}
			spec := queue.request.Workflow
			if spec == nil {
				t.Fatal("admitted stock workflow has no specification")
			}
			if spec.StartState != string(status) {
				t.Fatalf("mapped start=%q, want preserved task status %q", spec.StartState, status)
			}
			if queue.request.Contract.ExecutionSettingsVersion != 0 {
				t.Fatalf("unsupported provider received a settings contract: %+v", queue.request.Contract)
			}
			runner := worker.NewWorkflowRunner(&acceptingEntryMappingReporter{}, func(string) (coreexecutor.RuntimeEngine, error) { factories++; return engine, nil }, progressTestWorkspace{h.root}, entryNoGates{})
			lease := &coreexecutor.TaskLease{TaskID: id, LeaseToken: "entry-test", RequiredEngine: "entry-test", TaskSpec: queue.request.TaskSpec, Run: coreexecutor.RunBinding{Placement: "pool"}, Workflow: &coreexecutor.WorkflowSpec{ProcessName: spec.ProcessName, ProcessYAML: spec.ProcessYAML, StartState: spec.StartState, TargetState: spec.TargetState}}
			err := runner.RunWorkflow(context.Background(), lease)
			if !errors.Is(err, errEntryEngineObserved) || factories != 1 || len(engine.specs) != 1 {
				t.Fatalf("admitted work did not run: err=%v factories=%d executions=%d", err, factories, len(engine.specs))
			}
			if strings.Contains(engine.specs[0], "DESIGN stage") {
				t.Fatal("ordinary work ran artifact stage")
			}
			assertLateEntryStatusUnchanged(t, h, id, status)
		})
	}
}

type poolLoopBackEngine struct{ executions int }

func (e *poolLoopBackEngine) Execute(context.Context, coreexecutor.TaskLease, *coreexecutor.Workspace) (gate.StageOutput, error) {
	e.executions++
	return gate.StageOutput{}, nil
}

func TestDaemonWorkflowStartState_PoolArtifactLoopBack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	// A revision-only return to needs_design is excluded at admission. Without
	// a settings contract the run is legacy, so the loop-back is refused at
	// stage entry before the hook or engine; no hook is installed.
	raw := `process: {name: pool-revision-fixture}
initial: needs_design
states:
 - name: needs_design
   executor_action: design
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: design.store_review}
 - {name: in_progress, executor_action: implement}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: needs_design, to: [in_progress, completed]}
 - {from: in_progress, to: [needs_design]}
`
	lease := &coreexecutor.TaskLease{Run: coreexecutor.RunBinding{Placement: "pool"}, TaskID: "loop-task", LeaseToken: "loop-token", TaskSpec: json.RawMessage(`{"task":{}}`), Workflow: &coreexecutor.WorkflowSpec{ProcessYAML: raw, StartState: "in_progress"}}
	if _, err := coreexecutor.CheckLeaseExecution(*lease); err != nil {
		t.Fatalf("forward work was not admitted: %v", err)
	}
	engine := &poolLoopBackEngine{}
	factories := 0
	runner := worker.NewWorkflowRunner(&acceptingEntryMappingReporter{}, func(string) (coreexecutor.RuntimeEngine, error) { factories++; return engine, nil }, progressTestWorkspace{t.TempDir()}, entryNoGates{})
	err := runner.RunWorkflow(context.Background(), lease)
	var refusal *coreexecutor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != coreexecutor.ExecutionContractUnsupported || refusal.State != "needs_design" {
		t.Fatalf("missing stage-entry refusal: %v", err)
	}
	if factories != 1 || engine.executions != 1 {
		t.Fatalf("engine ran after entering needs_design: factories=%d executions=%d", factories, engine.executions)
	}
}
