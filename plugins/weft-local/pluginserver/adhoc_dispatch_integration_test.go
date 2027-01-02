//go:build unix

package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/procidentity"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// These read ports adapt the real dispatch protocol handlers; none fabricates
// policy, hydration or a task mutation.
type adhocReadPorts struct{ backend *daemonDispatchMCPBackend }

func (p adhocReadPorts) Get(ctx context.Context, id string) (*dispatch.DispatchTask, error) {
	raw, _ := json.Marshal(daemon.TaskGetParams{TaskID: id})
	data, err := p.backend.handleTaskGet(ctx, raw)
	if err != nil {
		return nil, err
	}
	var result daemon.TaskGetResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if result.Task == nil {
		return nil, nil
	}
	v := result.Task
	return &dispatch.DispatchTask{ID: v.ID, Title: v.Title, Status: v.Status, ProjectID: v.ContainerID, ReleaseID: v.ScopeID}, nil
}
func (p adhocReadPorts) Hydrate(ctx context.Context, args map[string]any) (*iexecutor.Quest, error) {
	return p.backend.hydrator.Hydrate(ctx, args)
}
func (p adhocReadPorts) ResolveWorkflowStartState(ctx context.Context, payload dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	var version int
	if payload.FreshAdhoc {
		version = daemonproto.AdhocEntryVersion
	}
	recovery := 0
	if payload.AllowRecovery {
		recovery = 1
	}
	raw, err := json.Marshal(daemonproto.WorkflowStartStateParams{StageRecoveryVersion: recovery, AdhocEntryVersion: version, TaskID: payload.TaskID, Status: payload.Status, RecordedState: payload.RecordedState})
	if err != nil {
		return dispatch.WorkflowStartStateAnswer{}, err
	}
	result, err := p.backend.handleWorkflowStartState(ctx, raw)
	if err != nil {
		return dispatch.WorkflowStartStateAnswer{}, err
	}
	var answer daemonproto.WorkflowStartStateResult
	if err := json.Unmarshal(result, &answer); err != nil {
		return dispatch.WorkflowStartStateAnswer{}, err
	}
	if answer.AdhocEntryVersion != version {
		return dispatch.WorkflowStartStateAnswer{}, errors.New("missing entry confirmation")
	}
	return dispatch.WorkflowStartStateAnswer{Recovery: answer.Recovery, RecoveryEnabled: answer.StageRecoveryVersion == 1, EntryChecked: version != 0, StartState: answer.StartState, Source: answer.Source, ProcessName: answer.ProcessName}, nil
}
func (p adhocReadPorts) ProjectProcessNameForTask(ctx context.Context, id string) (string, error) {
	return p.backend.taskSvc.ProjectProcessNameForTask(ctx, id)
}
func (p adhocReadPorts) ReopenForRedispatch(context.Context, string, string, string) error {
	return errors.New("unexpected redispatch")
}
func (p adhocReadPorts) RestoreEscalated(context.Context, string, string) error {
	return errors.New("unexpected restore")
}
func (p adhocReadPorts) EscalatedState() string { return "escalated" }

type adhocPolicyEngine struct {
	deliver     func(string) error
	fail        bool
	escalate    bool
	inspection  bool
	afterDrain  func(context.Context, executor.TaskLease) error
	hold        func(context.Context) error
	root        string
	calls       int
	environment []string
}

func (e *adhocPolicyEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	if len(e.environment) == 0 {
		return gate.StageOutput{}, errors.New("coordination engine explicit environment missing")
	}
	if e.inspection {
		ctx = execproc.WithProcessIdentityProbe(ctx, unavailableDrainProbe{})
	}
	e.root = ws.RootDir
	e.calls++
	if e.hold != nil {
		return gate.StageOutput{}, e.hold(ctx)
	}
	if e.deliver != nil {
		return gate.StageOutput{Stage: "work", Data: "local delivery"}, e.deliver(ws.RootDir)
	}
	if e.escalate {
		return gate.StageOutput{}, fixtureEscalation()
	}
	err := runAdhocPolicyEngine(ctx, ws.RootDir, e.environment)
	if err == nil && e.afterDrain != nil {
		err = e.afterDrain(ctx, lease)
	}
	if e.fail {
		return gate.StageOutput{}, errors.Join(err, errors.New("fixture handled failure"))
	}
	return gate.StageOutput{Stage: "work", Data: "local delivery"}, err
}

func runAdhocPolicyEngine(ctx context.Context, root string, env []string) error {
	runCtx, cancel := execproc.TimeoutContext(ctx, 10*time.Second, nil)
	defer cancel()
	readStart, writeStart, err := os.Pipe()
	if err != nil {
		return err
	}
	// Failed starts still need cleanup. The started path closes both ends below.
	defer func() { _ = readStart.Close() }()
	defer func() { _ = writeStart.Close() }()
	cmd := exec.CommandContext(runCtx, "/bin/sh", "-c", `
IFS= read -r start && [ "$start" = start ] || exit 21
printf 'local delivery\n' > delivery.txt
exec git -c maintenance.auto=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam fixture --allow-empty
`)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.WaitDelay = root, append([]string(nil), env...), readStart, time.Second
	execproc.ConfigureCommand(cmd)
	if err := execproc.StartObserved(runCtx, cmd); err != nil {
		return err
	}
	_ = readStart.Close()
	_, err = writeStart.WriteString("start\n")
	err = errors.Join(err, writeStart.Close())
	if err != nil {
		cancel()
	}
	waitErr := execproc.WaitObserved(runCtx, cmd)
	if err != nil {
		return errors.Join(fmt.Errorf("release observed ad hoc engine: %w", err), waitErr)
	}
	if waitErr != nil {
		return errors.Join(runCtx.Err(), waitErr)
	}
	return nil
}
func TestAdhocTaskBackedDispatch(t *testing.T) {
	t.Parallel()
	testAdhocTaskBackedDispatch(t, false)
}
func TestAdhocTaskBackedDispatchRefusesPlannedReleaseBeforeEngine(t *testing.T) {
	testAdhocTaskBackedDispatchWithRelease(t, adhocDispatchControl{}, false, true)
}

func fixtureEscalation() *executor.EscalationError {
	return &executor.EscalationError{Question: "Proceed with fixture?", Options: []string{"continue", "stop"}}
}

func TestPlacementEscalationInbox(t *testing.T) {
	for _, placement := range []string{"adhoc", "pool"} {
		t.Run(placement, func(t *testing.T) {
			if placement == "adhoc" {
				testAdhocTaskBackedDispatch(t, true, "engine_escalation")
				return
			}
			testPoolEscalationInbox(t)
		})
	}
}

func TestAdhocTaskBackedWorkflowDispatch(t *testing.T) {
	t.Parallel()
	testAdhocTaskBackedDispatch(t, true)
}

// Cancelling the dispatch context while the engine holds a stage must surface
// as a cancelled lease loss, not as a deadline or a provider-side refusal.
func TestAdhocTaskBackedDispatchCancellationReportsLeaseLoss(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	control := adhocDispatchControl{
		hold: func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		},
		onContext: func(ctx context.Context, cancel context.CancelFunc) {
			go func() {
				select {
				case <-entered:
					cancel()
				case <-ctx.Done():
				}
			}()
		},
	}
	testAdhocTaskBackedDispatchWithRelease(t, control, false, false)
}

const taskBackedWorkflowFixture = `process: {name: coordination-fixture}
initial: todo
states:
 - {name: todo}
 - {name: claimed}
 - {name: work_one, executor_action: implement}
 - {name: work_two, executor_action: implement}
 - {name: in_progress}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [work_one]}
 - {from: work_one, to: [work_two]}
 - {from: work_two, to: [completed]}
 - {from: completed, to: [in_progress]}
gate_bindings:
 - {transition: {from: work_one, to: work_two}, gate: fixture_delivery, auto: true}
 - {transition: {from: work_two, to: completed}, gate: fixture_delivery, auto: true}
gates: {fixture_delivery: {}}
universal_transitions: [escalated]
`

const taskBackedSingleStageWorkflow = `process: {name: coordination-fixture}
initial: in_progress
states:
 - {name: todo}
 - {name: claimed}
 - {name: in_progress, executor_action: implement}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [in_progress]}
 - {from: in_progress, to: [completed]}
 - {from: completed, to: [todo]}
universal_transitions: [escalated]
`

func TestVerificationEnvironmentAdhocDispatch(t *testing.T) {
	t.Setenv("GOTMPDIR", "")
	testAdhocTaskBackedDispatch(t, true, "missing_environment")
}

const environmentWorkflow = taskBackedSingleStageWorkflow + `gate_bindings:
 - {transition: {from: in_progress, to: completed}, gate: verification, auto: true}
gates: {verification: {}}
verification: {commands: [[/bin/test, -s, delivery.txt]], environment: {required: [GOTMPDIR]}}
`

type environmentGate struct {
	result *gate.GateResult
	// Run the standalone verification fixture under the test lifetime.
	// The CLI test separately exercises process observation under the lease.
	standalone context.Context
}

func (g *environmentGate) RunGates(ctx context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	input, ok := output.Data.(worker.WorkflowGateInput)
	if !ok || !input.WorkspaceManaged || !slices.Equal(names, []string{"verification"}) {
		return nil, errors.New("expected managed verification")
	}
	if g.standalone != nil {
		ctx = g.standalone
	}
	result, err := runtimegates.NewVerificationGateRunner(input.Root).RunLocal(ctx, names[0], output)
	if err != nil {
		return nil, err
	}
	g.result = result
	out := &gate.RunResult{Accepted: true}
	out.Merge(*result)
	return out, nil
}

type deliveryGate struct{ calls int }

func (g *deliveryGate) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	input, ok := output.Data.(worker.WorkflowGateInput)
	if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil {
		return nil, errors.New("fixture delivery gate lacks rooted metadata")
	}
	data, err := os.ReadFile(filepath.Join(input.Root, "delivery.txt"))
	if err != nil {
		return nil, err
	}
	g.calls++
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		if name != "fixture_delivery" {
			return nil, errors.New("production gate selected")
		}
		result.Merge(gate.GateResult{GateName: name, Passed: string(data) == "local delivery\n"})
	}
	return result, nil
}

// adhocDispatchControl steers one dispatch arm: the engine hook holds a stage,
// and onContext hands the arm the cancel function so it can end the dispatch
// context deterministically once the engine has entered that stage.
type adhocDispatchControl struct {
	fix       func(*coordFixture, dispatch.Deps, dispatch.DispatchInput, *adhocPolicyEngine)
	process   string
	claim     *claimDispatchCase
	hold      func(context.Context) error
	onContext func(context.Context, context.CancelFunc)
}

func testAdhocTaskBackedDispatch(t *testing.T, withWorkflow bool, faults ...string) {
	testAdhocTaskBackedDispatchWithRelease(t, adhocDispatchControl{}, withWorkflow, false, faults...)
}

func testAdhocTaskBackedDispatchWithRelease(t *testing.T, control adhocDispatchControl, withWorkflow, planned bool, faults ...string) {
	t.Helper()
	var opts []weftlocal.Option
	if control.claim != nil && control.claim.enforce {
		opts = append(opts, weftlocal.WithClaimAuthorshipEnforcement())
	}
	f := newCoordFixtureWithOptions(t, coordinationFixtureProcess, opts)
	var releaseID string
	if planned {
		task, err := f.store.GetTask(t.Context(), f.task)
		if err != nil {
			t.Fatal(err)
		}
		release, err := f.store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: task.ProjectID, Name: "Planned run", Status: "planned"})
		if err != nil {
			t.Fatal(err)
		}
		releaseID = release.ID
		if _, err := f.store.UpdateTask(t.Context(), f.task, model.UpdateTaskData{ReleaseID: &releaseID, ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
			t.Fatal(err)
		}
	}
	old := f.request(t, "reserve")
	if err := f.host.RecordIntent(t.Context(), f.adapter.Grant, taskcoord.Operation(old), adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	if err := f.host.AbandonUnadmitted(t.Context(), f.adapter.Grant, f.adapter.Binding, taskcoord.Operation(old)); err != nil {
		t.Fatal(err)
	}
	bindingRefusal := len(faults) > 0 && faults[0] == "binding_refusal"
	var decisionKey string
	if bindingRefusal && len(faults) > 1 {
		decisionKey = faults[1]
	}
	var check *environmentGate
	body := taskBackedSingleStageWorkflow
	if withWorkflow {
		body = taskBackedWorkflowFixture
		if bindingRefusal {
			body, _, _ = strings.Cut(environmentWorkflow, "verification: {commands:")
			body = strings.NewReplacer("executor_action: implement}", "executor_action: implement, escalation_state: escalated}", "terminal: true, terminal_kind: failure", "escalation_handler: escalated").Replace(body) + "hints:\n  escalation_handler.escalated: Surface the exact question\n"
			check = &environmentGate{standalone: t.Context()}
			faults = nil
		}
		if slices.Equal(faults, []string{"missing_environment"}) {
			body = environmentWorkflow
			check = &environmentGate{}
			faults = nil
		}
	}
	if control.process != "" {
		body = control.process
	}
	if err := os.WriteFile(filepath.Join(f.root, ".weft", "process.yaml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", f.root}, args...)...)
		cmd.Env = f.environ(t)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	ignore := ".weft/*.db*\n"
	if bindingRefusal {
		ignore += ".weft/verification.yaml\n"
	}
	if err := os.WriteFile(filepath.Join(f.root, ".gitignore"), []byte(ignore), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "delivery.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(f.runtimeInputs(t)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := newDaemonDispatchMCPBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	reads := adhocReadPorts{b}
	resolver, err := process.NewProcessResolver(t.Context(), f.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	failed := len(faults) > 0 && strings.HasPrefix(faults[0], "terminal_fail")
	inspection := len(faults) > 0 && faults[0] == "inspection_unknown_drain"
	unknownDrain := failed && faults[0] == "terminal_fail_unknown_drain"
	refusedTerminal := failed && faults[0] == "terminal_fail_unconfirmed"
	escalates := len(faults) > 0 && faults[0] == "engine_escalation"
	engine := &adhocPolicyEngine{fail: failed, inspection: inspection, escalate: escalates, environment: f.environ(t), hold: control.hold}
	if check != nil {
		engine.deliver = func(root string) error {
			if err := os.WriteFile(filepath.Join(root, "delivery.txt"), []byte("local delivery\n"), 0600); err != nil {
				return err
			}
			pruneGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "delivery")
			if bindingRefusal {
				return os.WriteFile(filepath.Join(root, ".weft", "verification.yaml"), []byte("verification: {commands: [[test, -s, delivery.txt]]}\n"), 0600)
			}
			return nil
		}
	}
	drainWithheld := false
	if unknownDrain {
		// Withhold the durable receipt needed to release the guard after an
		// ordinary failure. The inspection case exercises the workflow's
		// escalation when execution itself returns a process observation error.
		db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		engine.afterDrain = func(ctx context.Context, lease executor.TaskLease) error {
			result, err := db.ExecContext(ctx, `UPDATE adhoc_execution_drains SET phase='unknown', drain_receipt=NULL
				WHERE lease_token=? AND phase='drained' AND drain_receipt IS NOT NULL`, lease.LeaseToken)
			if err != nil {
				return err
			}
			rows, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if rows != 1 {
				return fmt.Errorf("withheld %d drain receipts, want 1", rows)
			}
			drainWithheld = true
			return nil
		}
	}
	delivery := &deliveryGate{}
	gates := runcomposition.GateRunner(nil)
	if withWorkflow {
		gates = delivery
		if check != nil {
			gates = check
		}
	}
	deps := dispatch.Deps{ProjectRoot: f.root, ProcessResolver: resolver, WorkflowStartStateResolver: reads, Hydration: &dispatch.DispatchDeps{Lifecycle: reads, Hydrator: reads}, PrerequisitePolicy: func(ctx context.Context, task dispatch.DispatchTask, force bool) (dispatch.PrerequisiteResult, error) {
		row, err := f.store.GetTask(ctx, task.ID)
		if err != nil {
			return dispatch.PrerequisiteResult{}, err
		}
		res, err := b.prerequisites.CheckPrerequisites(ctx, row, force)
		return dispatch.PrerequisiteResult{MayBegin: res.MayBegin, Reason: res.Reason}, err
	}, Adhoc: &dispatch.AdhocDeps{RuntimeInputs: f.runtimeInputs(t), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: workflow.NewPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, TaskOwner: "weft-local", TaskCall: f.adapter.Call, ReferenceBootstrap: func(context.Context, *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		return f.adapter.Bootstrap, nil
	}}}
	if refusedTerminal {
		original := deps.Adhoc.TaskCall
		deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			var request daemonproto.AdhocEffectParams
			if method == daemonproto.MethodTaskAdhocCancel || json.Unmarshal(raw, &request) == nil && request.Operation.Kind == "fail" {
				return nil, errors.New("fixture terminal provider unavailable")
			}
			return original(ctx, method, raw)
		}
	}
	var lost *daemonproto.AdhocEffectParams
	if len(faults) > 0 && !failed && !inspection && !escalates {
		original := deps.Adhoc.TaskCall
		deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			var request daemonproto.AdhocEffectParams
			if json.Unmarshal(raw, &request) == nil && request.Operation.Kind == faults[0] && lost == nil {
				// A separate receiver commits, then exits without returning its
				// receipt. Recovery must read durable facts after actual death.
				crashCoordinationReceiver(t, f, method, raw, f.adapter.Bootstrap)
				lost = &request
				return nil, errors.New("fixture receiver died after committed " + faults[0])
			}
			return original(ctx, method, raw)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if control.onContext != nil {
		control.onContext(ctx, cancel)
	}
	if planned {
		original := deps.Adhoc.TaskCall
		deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			reply, err := original(ctx, method, raw)
			var result daemonproto.AdhocEffectResult
			if json.Unmarshal(reply, &result) == nil && result.Receipt.Phase == "refused" {
				t.Logf("admission receipt: kind=%q message=%q", result.Receipt.RefusalKind, result.Receipt.Refusal)
			}
			return reply, err
		}
	}
	if check != nil {
		deps.Adhoc.WorkflowBuilder = func(reporter executor.TaskSource, factory worker.EngineFactory, provisioner executor.Provisioner) *worker.WorkflowRunner {
			runner := deps.Adhoc.Capabilities.Workflow(reporter, factory, provisioner)
			runner.SetRetryPolicyProvider(workflow.NewProvider())
			return runner
		}
	}
	input := dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: f.task, Executor: "fixture", Force: !withWorkflow}}
	if control.fix != nil {
		control.fix(f, deps, input, engine)
		return
	}
	if control.claim != nil {
		control.claim.run(t, f, deps, input, engine)
		return
	}
	outcome, err := dispatch.NewService(deps).Dispatch(ctx, input)
	if control.hold != nil {
		if err == nil || !strings.Contains(err.Error(), "lease lost: cancelled") {
			t.Fatalf("cancelled dispatch: %v (ctx.Err()=%v, context.Cause=%v)", err, ctx.Err(), context.Cause(ctx))
		}
		return
	}
	if bindingRefusal {
		if outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Observation.Terminal.Kind != executor.TerminalReportEscalate || check.result == nil || check.result.Passed || len(check.result.Violations) != 1 || check.result.Violations[0].Type != "verification_policy_binding" {
			t.Fatalf("gate=%+v outcome=%+v err=%v", check.result, outcome, err)
		}
		record, readErr := f.store.GetTask(ctx, f.task)
		if readErr != nil || record.Status != "escalated" {
			t.Fatalf("task=%+v err=%v", record, readErr)
		}
		rows, readErr := p.PendingEscalations(ctx, f.task)
		if readErr != nil || len(rows) != 1 {
			t.Fatalf("rows=%+v err=%v", rows, readErr)
		}
		row := rows[0]
		request := assertProjectedRun(t, p, record, row, outcome.Observation.RunID)
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("stored=%s title=%q description=%q", raw, row.Metadata["decision_title"], row.Metadata["decision_description"])
		if !strings.Contains(request.Question, "cannot bind verification policy") || strings.Contains(request.Question, "Surface the exact question") || row.Metadata["decision_title"] != "Human review requested at verification" || !strings.Contains(row.Metadata["decision_description"], "verification_policy_binding") || len(request.Options) != 3 || request.Options[0].Label != "Address the reported issue" || request.Options[2].Key != "record" {
			t.Fatal(request)
		}
		if decisionKey != "" {
			answer := map[string]any{"action": "answer", "request_id": request.ID, "option": decisionKey, "decided_by": "human"}
			if decisionKey == "record" {
				raw, _ := json.Marshal(answer)
				if _, err := p.HandleRequest(ctx, "decisions", raw); err == nil {
					t.Fatal("record without note accepted")
				}
			}
			answer["note"] = "Check the committed policy"
			payload, _ := json.Marshal(answer)
			receipt, err := p.HandleRequest(ctx, "decisions", payload)
			if err != nil || !strings.Contains(string(receipt), decisionKey) || !strings.Contains(string(receipt), "Check the committed policy") {
				t.Fatalf("answer=%s err=%v", receipt, err)
			}
			current, err := f.store.GetTask(ctx, f.task)
			want := model.TaskStatusInProgress
			if decisionKey == "record" {
				want = model.TaskStatusEscalated
			}
			if err != nil || current.Status != want || engine.calls != 1 {
				t.Fatalf("answer effects=%+v err=%v", current, err)
			}
		}
		return
	}
	if check != nil {
		result := check.result
		if engine.calls != 1 || result == nil || result.Passed || len(result.Violations) != 1 || result.Violations[0].Type != "missing_env" || !strings.Contains(result.Violations[0].Description, "GOTMPDIR") {
			t.Fatalf("calls=%d gate=%+v dispatch=%v", engine.calls, result, err)
		}
		return
	}
	if planned {
		var refusal *transport.ProtocolError
		want := "release " + releaseID + " is still in \"planned\"; pass plan_review and flip to in_progress before starting implementation work: invalid"
		if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || refusal.ErrorKind() != "release_not_in_progress" || refusal.Message != want || ctx.Err() != nil {
			t.Fatalf("planned run must return a typed release refusal before deadline: %v", err)
		}
		if engine.calls != 0 || outcome.Observation != nil {
			t.Fatalf("refused admission launched the engine or emitted a terminal observation: %+v", outcome.Observation)
		}
		return
	}
	if len(faults) > 0 && !failed && !inspection && !escalates {
		verifyAdhocDispatchCrashRecovery(t, f, engine, lost, outcome, err)
		return
	}

	if escalates {
		if outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Observation.Terminal.Kind != executor.TerminalReportEscalate {
			t.Fatalf("expected accepted escalation: %+v %v", outcome, err)
		}
		record, readErr := f.store.GetTask(ctx, f.task)
		if readErr != nil || record.Status != "escalated" {
			t.Fatalf("task = %+v, %v", record, readErr)
		}
		rows, readErr := p.PendingEscalations(ctx, f.task)
		if readErr != nil || len(rows) != 1 {
			t.Fatalf("pending = %+v, %v", rows, readErr)
		}
		row := rows[0]
		branch := row.Metadata["lease_branch"]
		cmd := exec.CommandContext(t.Context(), "git", "-C", f.root, "rev-parse", branch)
		cmd.Env = f.environ(t)
		head, lookupErr := cmd.Output()
		if !strings.HasPrefix(branch, "refs/heads/weft/lease/") || lookupErr != nil {
			t.Fatalf("unexpected pending escalation: %+v, lease head=%q lookup=%v", row, head, lookupErr)
		}
		assertFixtureInbox(t, row, branch, strings.TrimSpace(string(head)), outcome.Observation.RunID)
		if len(faults) > 1 && faults[1] == "handoff" {
			assertRunHandoff(t, p, f, record, row, outcome.Observation.RunID, branch, strings.TrimSpace(string(head)), engine)
		}

		return
	}

	if inspection {
		var proof *execproc.ProcessObservationError
		if !errors.As(err, &proof) || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Observation.Terminal.Kind != executor.TerminalReportEscalate || f.count(t, "adhoc_task_guards") != 1 || engine.calls != 1 || delivery.calls != 0 {
			t.Fatalf("workflow process inspection lost cause/hold: outcome=%+v err=%v", outcome.Observation, err)
		}
		terminals := 0
		for _, receipt := range outcome.Observation.Events {
			if receipt.Event == nil || receipt.Event.Kind != "terminal_outcome" {
				continue
			}
			terminals++
			var payload executor.TerminalPayload
			if e := json.Unmarshal(receipt.Event.Payload, &payload); e != nil {
				t.Fatal(e)
			}
			if payload.Diagnostic == nil || payload.Diagnostic.Reason != "PROCESS_DRAIN_UNCONFIRMED" || payload.Event.Diagnostic == nil || *payload.Diagnostic != *payload.Event.Diagnostic {
				t.Fatalf("workflow terminal diagnostic missing: %s", receipt.Event.Payload)
			}
		}
		if terminals != 1 {
			t.Fatalf("terminal count=%d", terminals)
		}
		if _, e := os.Stat(engine.root); e != nil {
			t.Fatalf("inspection workspace not retained: %v", e)
		}
		return
	}

	if failed {
		if unknownDrain && !drainWithheld {
			t.Fatalf("fixture did not withhold durable drain proof: %v", err)
		}
		if err == nil || outcome.Observation == nil || outcome.Observation.Terminal.Confirmed == refusedTerminal || outcome.Observation.Terminal.Kind != executor.TerminalReportFail {
			t.Fatalf("expected honest failure receipt: %v %+v", err, outcome.Observation)
		}
		want := 0
		if unknownDrain || refusedTerminal {
			want = 1
		}
		if count := f.count(t, "adhoc_task_guards"); count != want {
			t.Fatalf("task guard release did not follow terminal/drain proof: count=%d want=%d", count, want)
		}
		return
	}

	if err != nil {
		t.Fatalf("task-backed dispatch: %v (ctx.Err()=%v, context.Cause=%v)", err, ctx.Err(), context.Cause(ctx))
	}
	if outcome.Result == nil || outcome.Result.HeadCommit == "" || !outcome.Observation.Terminal.Confirmed || engine.root == f.root {
		t.Fatalf("task-backed result=%+v", outcome)
	}
	task, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "completed" || task.LockedBy != "" {
		t.Fatalf("task policy/release not completed: %+v", task)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var payload []byte
	if err := db.QueryRow(`SELECT payload FROM adhoc_operations WHERE run_id=? AND kind='complete' AND state='confirmed'`, outcome.RunID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var frozen struct {
		Value struct {
			Command struct {
				Result *executor.RunResult `json:"result"`
			} `json:"command"`
		} `json:"value"`
	}
	if err := json.Unmarshal(payload, &frozen); err != nil {
		t.Fatal(err)
	}
	if frozen.Value.Command.Result == nil || frozen.Value.Command.Result.WorkspaceResultRef == nil || frozen.Value.Command.Result.WorkspaceResultRef.HeadCommit != outcome.Result.HeadCommit {
		t.Fatalf("terminal intent lost frozen result: %s", payload)
	}
	if withWorkflow && (engine.calls != 2 || delivery.calls != 2) {
		t.Fatalf("task-backed workflow skipped states/gates: engines=%d gates=%d", engine.calls, delivery.calls)
	}
	var guards int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM adhoc_task_guards`).Scan(&guards); err != nil || guards != 0 {
		t.Fatalf("task guard not retired: %d %v", guards, err)
	}
}

func TestAdhocConfirmedFailureReleasesTaskGuard(t *testing.T) {
	t.Parallel()
	testAdhocTaskBackedDispatch(t, false, "terminal_fail")
}

// This fault is only the independent census availability port; launch identity
// and all physical execution, receipts and authority remain real.
type unavailableDrainProbe struct{}

func (unavailableDrainProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return (procidentity.ExecutionProbe{}).Capture(ctx, pid)
}
func (unavailableDrainProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, errors.New("fixture independent census unavailable")
}
func TestAdhocMissingDrainProofRetainsTaskGuard(t *testing.T) {
	t.Parallel()
	testAdhocTaskBackedDispatch(t, false, "terminal_fail_unknown_drain")
}
func TestAdhocUnconfirmedTerminalRetainsTaskGuard(t *testing.T) {
	t.Parallel()
	testAdhocTaskBackedDispatch(t, false, "terminal_fail_unconfirmed")
}

func TestAdhocWorkflowMissingDrainProofRetainsTaskGuard(t *testing.T) {
	t.Parallel()
	testAdhocTaskBackedDispatch(t, true, "inspection_unknown_drain")
}

func assertFixtureInbox(t *testing.T, row *daemonesc.Escalation, branch, head, run string) {
	t.Helper()
	decision := fixtureEscalation()
	if row.Question != decision.Question || !slices.Equal(row.Options, append(decision.Options, "investigate manually")) ||
		row.ResolvedAt != nil || run == "" || row.Metadata["run_id"] != run ||
		row.Metadata["origin_stage"] != "work_one" || row.Metadata["lease_branch"] != branch ||
		row.Metadata["lease_head"] != head {
		t.Fatalf("unexpected pending escalation: %+v", row)
	}
}

func testPoolEscalationInbox(t *testing.T) {
	t.Helper()
	source := newCoordFixture(t)
	f := newCorePoolFixtureWithAdhoc(t, source, taskBackedWorkflowFixture)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", f.root}, args...)...)
		cmd.Env = source.environ(t)
		out, err := cmd.CombinedOutput()
		poolFixtureOK(t, string(out), err)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "initial")
	commit := git("rev-parse", "HEAD")
	d := f.Dispatch()
	w, lease, ctx := f.acquire("pool-worker")
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		BaseDir: filepath.Join(source.runtime, "worktrees"), SourceRoot: f.root, StartCommit: commit,
	})
	poolFixtureOK(t, "create pool workspace provisioner", err)
	engine := &adhocPolicyEngine{escalate: true, environment: source.environ(t)}
	runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{
		Reporter: w.TaskSource, Provisioner: provisioner, Gates: &deliveryGate{},
		EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
		Locker:        w.TaskLocker, LockerID: w.Identity.WorkerID,
	})
	observed, runErr := runner.RunOnce(ctx, worker.RunInput{
		Lease: *lease, Authority: w.TaskLeaser, NextSequence: 1, RenewalCadence: time.Second,
	})
	var task model.Task
	f.read("get", map[string]any{"task_id": d.TaskID}, &task)
	var inbox struct{ Data []*daemonesc.Escalation }
	f.read("list_escalations", map[string]any{"task_id": d.TaskID}, &inbox)
	if task.Status != "escalated" || len(inbox.Data) != 1 || engine.calls != 1 || !observed.Terminal.Confirmed {
		t.Fatalf("task=%s inbox=%+v engine calls=%d run error=%v", task.Status, inbox, engine.calls, runErr)
	}
	branch := inbox.Data[0].Metadata["lease_branch"]
	if !strings.HasPrefix(branch, "refs/heads/weft/lease/") {
		t.Fatalf("unexpected lease branch %q", branch)
	}
	assertFixtureInbox(t, inbox.Data[0], branch, git("rev-parse", branch), lease.Run.RunID)
	assertProjectedRun(t, f.provider, &task, inbox.Data[0], lease.Run.RunID)
}

func TestEscalationAnsweredThroughDecisionsResumesRun(t *testing.T) {
	testAdhocTaskBackedDispatch(t, true, "engine_escalation", "handoff")
}
func assertProjectedRun(t *testing.T, p *weftlocal.Plugin, task *model.Task, row *daemonesc.Escalation, run string) model.HumanDecisionRequest {
	t.Helper()
	query, _ := json.Marshal(map[string]any{"action": "list", "view": "requests", "project_id": task.ProjectID, "task_id": task.ID})
	raw, err := p.HandleRequest(t.Context(), "decisions", query)
	var page struct{ Items []model.HumanDecisionRequest }
	if err != nil || json.Unmarshal(raw, &page) != nil || len(page.Items) != 1 {
		t.Fatalf("projected escalation: %s %v", raw, err)
	}
	request := page.Items[0]
	if request.RunID != run || request.TaskID != task.ID || request.EscalationID != row.ID || request.Question != row.Question || len(request.Options) != len(row.Options)+1 {
		t.Fatal(request)
	}
	for n, label := range row.Options {
		if request.Options[n].Label != label || request.Options[n].Effect != "redirected" {
			t.Fatal(request.Options)
		}
	}
	return request
}

func assertRunHandoff(t *testing.T, p *weftlocal.Plugin, f *coordFixture, record *model.Task, row *daemonesc.Escalation, run, branch, head string, engine *adhocPolicyEngine) {
	t.Helper()
	ctx := t.Context()
	call := func(params map[string]any) json.RawMessage {
		raw, _ := json.Marshal(params)
		result, err := p.HandleRequest(ctx, "decisions", raw)
		if err != nil {
			t.Fatalf("%v: %v", params, err)
		}
		return result
	}
	request := assertProjectedRun(t, p, record, row, run)
	call(map[string]any{"action": "request", "project_id": record.ProjectID, "question": "Project?", "options": []map[string]string{{"key": "ok", "label": "OK"}}})
	var mixed struct{ Items []model.HumanDecisionRequest }
	raw := call(map[string]any{"action": "list", "view": "requests", "project_id": record.ProjectID})
	if json.Unmarshal(raw, &mixed) != nil || len(mixed.Items) != 2 || mixed.Items[0].SubjectKind == mixed.Items[1].SubjectKind {
		t.Fatal(string(raw))
	}
	queue, status, work, kb := f.count(t, "task_queue"), f.count(t, "task_status_log"), f.count(t, "work_logs"), f.count(t, "decisions")
	answer := map[string]any{"action": "answer", "request_id": request.ID, "option": "choice_1", "decided_by": "human"}
	saved := call(answer)
	if string(call(answer)) != string(saved) {
		t.Fatal("receipt changed")
	}
	var wait struct{ Request json.RawMessage }
	raw = call(map[string]any{"action": "await", "request_id": request.ID, "timeout_seconds": 0})
	if json.Unmarshal(raw, &wait) != nil || string(wait.Request) != string(saved) {
		t.Fatal(string(raw))
	}
	answer["option"] = "choice_2"
	rival, _ := json.Marshal(answer)
	if _, err := p.HandleRequest(ctx, "decisions", rival); err == nil {
		t.Fatal("competing answer won")
	}
	current, err := f.store.GetTask(ctx, f.task)
	if err != nil || current.Status != model.TaskStatusInProgress || current.ClaimedBy != "operator" || current.AssignedTo != "operator" || engine.calls != 1 {
		t.Fatalf("human handoff: %+v %v", current, err)
	}
	// localAudit.RecordWork intentionally declines escalation_resolved.
	// Status history is the shared resolver's durable work audit.
	var edges int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM task_status_log WHERE task_id=? AND from_status='escalated' AND to_status='in_progress' AND changed_by='operator' AND reason='escalation resolved'", f.task).Scan(&edges); err != nil || edges != 1 {
		t.Fatal("missing human handoff history", edges, err)
	}
	if f.count(t, "task_queue") != queue || f.count(t, "task_status_log") != status+1 || f.count(t, "work_logs") != work || f.count(t, "decisions") != kb+1 {
		t.Fatal("unexpected handoff effects")
	}
	if pending, err := p.PendingEscalations(ctx, f.task); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	cmd := exec.CommandContext(ctx, "git", "-C", f.root, "rev-parse", branch)
	cmd.Env = f.environ(t)
	if got, err := cmd.Output(); err != nil || strings.TrimSpace(string(got)) != head {
		t.Fatal("changed retained head", err)
	}
}

func TestRunDefaultChoiceEffects(t *testing.T) {
	for _, key := range []string{"choice_1", "choice_2", "record"} {
		t.Run(key, func(t *testing.T) { testAdhocTaskBackedDispatch(t, true, "binding_refusal", key) })
	}
	row := storedGatePrompt(t, "Test checkout failed")
	if !slices.Equal(row.Options, []string{"Address the reported issue", "investigate manually"}) {
		t.Fatalf("unexpected actions %q", row.Options)
	}
}

func TestAdhocVerificationRequest(t *testing.T) {
	testAdhocTaskBackedDispatch(t, true, "binding_refusal")
}
