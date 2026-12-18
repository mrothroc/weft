//go:build unix

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const adhocWorkflowFixture = `process: {name: adhoc-fixture}
initial: prepare
states:
 - {name: prepare, executor_action: implement, prompt_template: "fixture state one"}
 - {name: finish, executor_action: implement, prompt_template: "fixture state two"}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: prepare, to: [finish]}
 - {from: finish, to: [done]}
gate_bindings:
 - {transition: {from: prepare, to: finish}, gate: fixture_content, auto: true}
 - {transition: {from: finish, to: done}, gate: fixture_content, auto: true}
gates: {fixture_content: {}}
`

type adhocEngine struct {
	t              *testing.T
	mu             sync.Mutex
	roots, prompts []string
}

func (e *adhocEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	if ws.ManagedIdentity == nil || ws.ManagedIdentity.RunID != lease.Run.RunID || ws.TaskID != lease.TaskID || strings.Contains(ws.RootDir, lease.Run.RunID) {
		return gate.StageOutput{}, errors.New("worktree record lost opaque run/lease carriage")
	}
	e.mu.Lock()
	e.roots = append(e.roots, ws.RootDir)
	e.prompts = append(e.prompts, string(lease.TaskSpec))
	e.mu.Unlock()
	// A real fixture engine writes and commits in the provisioned workspace. It
	// uses the production process observer and cancellation path, never a live cwd.
	result := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", `i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done; printf 'fixture stage\n' >> result.txt; exec git -c maintenance.auto=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam fixture`}, Dir: ws.RootDir, Timeout: 10 * time.Second, WaitDelay: time.Second})
	if result.Err != nil {
		e.t.Logf("fixture process: %+v", result)
		return gate.StageOutput{}, result.Err
	}
	return gate.StageOutput{Stage: "work", Data: "fixture content committed"}, nil
}

type contentGate struct {
	mu     sync.Mutex
	inputs []worker.WorkflowGateInput
}

func (g *contentGate) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	input, ok := output.Data.(worker.WorkflowGateInput)
	if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil || input.Title == "" {
		return nil, errors.New("fixture gate lacks rooted metadata")
	}
	content, err := os.ReadFile(filepath.Join(input.Root, "result.txt"))
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	g.inputs = append(g.inputs, input)
	g.mu.Unlock()
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		if name != "fixture_content" {
			return nil, errors.New("unexpected production gate")
		}
		result.Merge(gate.GateResult{GateName: name, Passed: strings.Contains(string(content), "fixture stage")})
	}
	return result, nil
}
func fixtureGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fixtureGitDisableBackgroundMaintenance turns off Git's background maintenance
// at repository scope. Recent Git runs `git maintenance run --auto --detach`
// (and `git gc --auto`) after commands such as `git commit`; the detached
// process creates and removes lock files under `.git` while a test snapshots the
// tree. A per-command `-c` only covers the command that carries it, and the code
// under test later runs Git in this repository without any `-c` hook, so the two
// keys are written to the repository config: that is the only scope that covers
// both the fixture build and every later command.
func fixtureGitDisableBackgroundMaintenance(t *testing.T, root string) {
	t.Helper()
	fixtureGit(t, root, "config", "maintenance.auto", "false")
	fixtureGit(t, root, "config", "gc.auto", "0")
}

// fixtureGitInit initializes a fixture repository and immediately disables its
// background maintenance (see fixtureGitDisableBackgroundMaintenance).
func fixtureGitInit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out := fixtureGit(t, root, append([]string{"init", "-q"}, args...)...)
	fixtureGitDisableBackgroundMaintenance(t, root)
	return out
}
func adhocFixture(t *testing.T, workflow bool) (string, *adhocEngine, *contentGate, *dispatch.AdhocDeps, dispatch.Deps) {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	fixtureGitInit(t, root)
	fixtureGit(t, root, "config", "user.name", "Fixture")
	fixtureGit(t, root, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".weft/daemon.db*\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	// Mark the fixture as an initialized weft project so its run state keeps to
	// the project store, matching the production resolver.
	if err := os.WriteFile(filepath.Join(root, ".weft", "project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if workflow {
		if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(adhocWorkflowFixture), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "result.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", ".")
	fixtureGit(t, root, "commit", "-qm", "initial")
	engine := &adhocEngine{t: t}
	gates := &contentGate{}
	a := &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, GateNames: []string{"fixture_content"}, LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second}}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Adhoc: a}
	return root, engine, gates, a, deps
}
func adhocInput() dispatch.DispatchInput {
	return dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture work", Executor: "fixture"}}
}
func TestAdhocTasklessFlatManagedGateInput(t *testing.T) {
	root, engine, gates, _, deps := adhocFixture(t, false)
	before := fixtureGit(t, root, "rev-parse", "HEAD")
	deps.ValidateBindings = func(string) error { t.Fatal("taskless dispatch asked for daemon/task binding"); return nil }
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err != nil {
		t.Fatal(err)
	}
	if out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Result == nil || out.Result.RefName == "" || out.Result.HeadCommit == "" {
		t.Fatalf("missing retained result: %+v", out)
	}
	if len(engine.roots) != 1 || engine.roots[0] == root || len(gates.inputs) != 1 || gates.inputs[0].TaskID != "" {
		t.Fatalf("wrong flat workspace/task: roots=%v gates=%+v", engine.roots, gates.inputs)
	}
	if _, err := os.Stat(engine.roots[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed worktree remains: %v", err)
	}
	if fixtureGit(t, root, "rev-parse", "HEAD") != before {
		t.Fatal("live checkout changed")
	}
	if fixtureGit(t, root, "rev-parse", out.Result.RefName) != out.Result.HeadCommit || fixtureGit(t, root, "show", out.Result.RefName+":result.txt") != "fixture stage" {
		t.Fatal("result branch is unreachable or incomplete")
	}
	if out.Result.HeadCommit == before || fixtureGit(t, root, "remote") != "" {
		t.Fatal("result was not a local retained commit")
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	assertAdhocGrantReleased(t, db, out.RunID)
	var tasks int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('tasks','task_queue')`).Scan(&tasks); err != nil || tasks != 0 {
		t.Fatalf("taskless created task/queue: %d %v", tasks, err)
	}
	var run, task string
	var attempt int
	if err := db.QueryRow(`SELECT run_id,attempt,COALESCE(task_ref,'') FROM adhoc_grants`).Scan(&run, &attempt, &task); err != nil || run != out.RunID || attempt != 1 || task != "" {
		t.Fatalf("bad host grant: %s %d %s %v", run, attempt, task, err)
	}
}
func TestAdhocTasklessFlatMissingBuilderRefuses(t *testing.T) {
	_, engine, gates, a, deps := adhocFixture(t, false)
	a.WorkflowBuilder = func(executor.TaskSource, worker.EngineFactory, executor.Provisioner) *worker.WorkflowRunner {
		return nil
	}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) {
		t.Fatalf("missing typed builder refusal: %v", err)
	}
	if len(gates.inputs) != 0 || out.Observation == nil || out.Observation.Terminal.Attempted {
		t.Fatalf("missing builder reached gate/terminal: %+v", out)
	}
	if len(engine.roots) != 1 {
		t.Fatalf("engine observation changed: %v", engine.roots)
	}
	if _, err := os.Stat(engine.roots[0]); err != nil {
		t.Fatalf("recovery removed workspace: %v", err)
	}
}
func TestAdhocTwoStateWorkflow(t *testing.T) {
	root, engine, gates, _, deps := adhocFixture(t, true)
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err != nil {
		t.Fatal(err)
	}
	if len(engine.roots) != 2 || engine.roots[0] != engine.roots[1] || len(gates.inputs) != 2 {
		t.Fatalf("workflow skipped states/gates: roots=%v gates=%d", engine.roots, len(gates.inputs))
	}
	if !strings.Contains(engine.prompts[0], "fixture state one") || !strings.Contains(engine.prompts[1], "fixture state two") {
		t.Fatalf("workflow prompts=%v", engine.prompts)
	}
	if out.Result == nil || fixtureGit(t, root, "show", out.Result.RefName+":result.txt") != "fixture stage\nfixture stage" {
		t.Fatalf("workflow result absent: %+v", out)
	}
}
func TestAdhocTasklessPromptDoesNotCreateTask(t *testing.T) {
	_, _, _, _, deps := adhocFixture(t, false)
	deps.TaskCreator = panicTaskCreator{}
	if _, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput()); err != nil {
		t.Fatal(err)
	}
}

type panicTaskCreator struct{}

func (panicTaskCreator) CreateTask(context.Context, string, string, string, string) (string, error) {
	panic("ad hoc dispatch must not create a task")
}
func TestAdhocAdmissionReplayDoesNotExecute(t *testing.T) {
	_, engine, _, _, deps := adhocFixture(t, false)
	var mints atomic.Int32
	deps.MintRunID = func() string { mints.Add(1); return "fixture-opaque-run" }
	svc := dispatch.NewService(deps)
	input := adhocInput()
	input.AdmissionKey = "same"
	first, err := svc.Dispatch(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Dispatch(t.Context(), input)
	if !errors.Is(err, dispatch.ErrDispatchReplay) || second.RunID != first.RunID || mints.Load() != 1 || len(engine.roots) != 1 {
		t.Fatalf("duplicate admission reran: %+v %v", second, err)
	}
	input.Prompt = "changed"
	if _, err := svc.Dispatch(t.Context(), input); err == nil {
		t.Fatal("changed admission input accepted")
	}
}

// A capability-dependent provider section must survive the very same injected
// objects used by pool composition, including for a taskless ad hoc workflow.
type sectionExtractor struct {
	worker.PromptContextExtractor
	enabled bool
	calls   atomic.Int32
}

func (e *sectionExtractor) Extract(raw []byte) worker.PromptFields {
	e.calls.Add(1)
	fields := e.PromptContextExtractor.Extract(raw)
	if e.enabled {
		fields.AcceptanceBlock = "## Fixture capability section\nCapability is present"
	}
	return fields
}
func TestAdhocPoolCapabilityWiring(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "present"}[enabled], func(t *testing.T) {
			_, engine, gates, a, deps := adhocFixture(t, true)
			extractor := &sectionExtractor{PromptContextExtractor: worker.DefaultPromptContextExtractor(), enabled: enabled}
			bundle := runcomposition.Capabilities{Gates: gates, Prompts: extractor}
			a.Capabilities = bundle
			// Verify the shared pool composition retains the same object identities,
			// then observe their actual prompt/gate use through ad hoc seam execution.
			loop := worker.NewWorkerLoop(nil, nil, nil, a.EngineFactory, nil, bundle.Gates, worker.WorkerIdentity{}, 1, time.Second, time.Second)
			bundle.ConfigurePool(loop)
			field := reflect.ValueOf(loop).Elem().FieldByName("workflowRunner").Elem().FieldByName("promptCtxExtractor")
			if field.Elem().Pointer() != reflect.ValueOf(extractor).Pointer() {
				t.Fatal("pool replaced prompt extractor")
			}
			poolGates := reflect.ValueOf(loop).Elem().FieldByName("gateRunner")
			if poolGates.Elem().Pointer() != reflect.ValueOf(gates).Pointer() {
				t.Fatal("pool replaced gate runner")
			}
			_, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
			if err != nil {
				t.Fatal(err)
			}
			for _, prompt := range engine.prompts {
				var q iexecutor.Quest
				if err := json.Unmarshal([]byte(prompt), &q); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(q.Task.Description, "## Fixture capability section") != enabled {
					t.Fatalf("ad hoc dropped capability section: %s", q.Task.Description)
				}
			}
			if extractor.calls.Load() == 0 || len(gates.inputs) != 2 {
				t.Fatal("ad hoc did not use shared capabilities")
			}
		})
	}
}

func TestUnifiedDispatchPoolPlacement(t *testing.T) {
	svc, c := newService(t)
	out, err := svc.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "pool", EnqueueInput: dispatch.EnqueueInput{TaskID: "task", Executor: "engine", Workflow: "simple-pipeline", Target: "cloud"}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Queue == nil || out.Observation != nil || out.Placement != "pool" || len(c.requests) != 1 || c.requests[0].Run.Placement != "pool" {
		t.Fatalf("unified pool placement changed: %+v", out)
	}
}
func TestAdhocMalformedWorkflowCannotBecomeFlat(t *testing.T) {
	root, engine, _, _, deps := adhocFixture(t, false)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	input := adhocInput()
	input.Force = true
	if _, err := dispatch.NewService(deps).Dispatch(t.Context(), input); err == nil || len(engine.roots) != 0 {
		t.Fatalf("force masked malformed workflow: %v", err)
	}
}

type escalationFixtureExecutor struct{}

func (escalationFixtureExecutor) Execute(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	events := make(chan iexecutor.Event, 1)
	events <- iexecutor.EscalateEvent{Question: "fixture decision"}
	close(events)
	return events, nil
}
func TestAdhocEngineEscalationOneTerminal(t *testing.T) {
	root, _, gates, a, deps := adhocFixture(t, false)
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return escalationFixtureExecutor{}, nil })
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	a.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err == nil || out.Observation == nil || out.Observation.Terminal.Kind != executor.TerminalReportEscalate || !out.Observation.Terminal.Confirmed {
		t.Fatalf("escalation outcome lost: %+v err=%v", out.Observation, err)
	}
	if len(gates.inputs) != 0 {
		t.Fatal("escalated engine evaluated success gates")
	}
	terminalEvents := 0
	for _, delivery := range out.Observation.Events {
		if delivery.Event != nil && delivery.Event.Kind == "terminal_outcome" {
			terminalEvents++
		}
	}
	if terminalEvents != 1 {
		t.Fatalf("terminal observations=%d", terminalEvents)
	}

	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	assertAdhocGrantReleased(t, db, out.RunID)
	var total, escalations int
	if err := db.QueryRow(`SELECT count(*),COALESCE(sum(kind='escalate'),0) FROM adhoc_operations WHERE kind IN ('complete','fail','escalate') AND state='confirmed'`).Scan(&total, &escalations); err != nil {
		t.Fatal(err)
	}
	if total != 1 || escalations != 1 {
		t.Fatalf("terminal reports: total=%d escalations=%d", total, escalations)
	}
}

func TestAdhocExplicitEngineWithoutRegistry(t *testing.T) {
	for _, name := range []string{"fixture", ""} {
		t.Run("engine-"+name, func(t *testing.T) {
			_, engine, _, _, deps := adhocFixture(t, false)
			input := adhocInput()
			input.Executor = name
			p, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, dispatch.ConfigSnapshot{})
			if p != nil {
				defer p.FinalizeSession(t.Context())
			}
			if name == "" {
				if err == nil || !strings.Contains(err.Error(), "executor is required") {
					t.Fatalf("omitted injected engine admitted: %v", err)
				}
			} else if err != nil {
				t.Fatalf("explicit injected engine refused: %v", err)
			}
			if len(engine.roots) != 0 {
				t.Fatal("preparation invoked injected engine")
			}
		})
	}
}

func assertAdhocGrantReleased(t *testing.T, db *sql.DB, runID string) {
	t.Helper()
	var state string
	if err := db.QueryRow("SELECT state FROM adhoc_grants WHERE run_id=?", runID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if !adhoclease.GrantReleased(state) {
		t.Fatalf("grant retained authority: state=%q", state)
	}
	// Current dispatch retires every outcome through Fence, including success.
	if state != "revoked" {
		t.Fatalf("dispatch did not fence grant: state=%q", state)
	}
}

type failedAdhocEngine struct{}

func (failedAdhocEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, errors.New("fixture engine failed")
}

func TestAdhocFailedRunGrantReleased(t *testing.T) {
	root, _, _, a, deps := adhocFixture(t, false)
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return failedAdhocEngine{}, nil }
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err == nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportFail {
		t.Fatalf("failure outcome lost: %+v err=%v", out.Observation, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	assertAdhocGrantReleased(t, db, out.RunID)
}
