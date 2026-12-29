//go:build unix

// Package adhoctest shares isolated execution fixtures between the dispatch test binaries.
package adhoctest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/runtimeinputs"
)

const Workflow = `process: {name: adhoc-fixture}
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

// Engine records prompts and commits fixture output in the provisioned worktree.
type Engine struct {
	t              *testing.T
	mu             sync.Mutex
	roots, prompts []string
}

func (e *Engine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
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

// ContentGate checks the committed output against each workflow gate input.
type ContentGate struct {
	mu     sync.Mutex
	inputs []worker.WorkflowGateInput
}

func (g *ContentGate) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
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

func Git(t *testing.T, root string, args ...string) string {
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
	Git(t, root, "config", "maintenance.auto", "false")
	Git(t, root, "config", "gc.auto", "0")
}

// GitInit initializes a fixture repository and immediately disables its
// background maintenance (see fixtureGitDisableBackgroundMaintenance).
func GitInit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out := Git(t, root, append([]string{"init", "-q"}, args...)...)
	fixtureGitDisableBackgroundMaintenance(t, root)
	return out
}

// New creates a private Git project and dispatch dependencies for a flat or workflow run.
func New(t *testing.T, workflow bool) (string, *Engine, *ContentGate, *dispatch.AdhocDeps, dispatch.Deps) {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	GitInit(t, root)
	Git(t, root, "config", "user.name", "Fixture")
	Git(t, root, "config", "user.email", "fixture@example.invalid")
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
		if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(Workflow), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "result.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	Git(t, root, "add", ".")
	Git(t, root, "commit", "-qm", "initial")
	engine := NewEngine(t)
	gates := &ContentGate{}
	a := &dispatch.AdhocDeps{RuntimeInputs: runtimeinputs.Capture(), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, GateNames: []string{"fixture_content"}, LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second}}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Adhoc: a}
	return root, engine, gates, a, deps
}

func Input() dispatch.DispatchInput {
	return dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture work", Executor: "fixture"}}
}

type PanicTaskCreator struct{}

func (PanicTaskCreator) CreateTask(context.Context, string, string, string, string) (string, error) {
	panic("ad hoc dispatch must not create a task")
}

type FailedEngine struct{}

func (FailedEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, errors.New("fixture engine failed")
}

func NewEngine(t *testing.T) *Engine { return &Engine{t: t} }

func (e *Engine) RecordRoot(root string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.roots = append(e.roots, root)
}

func (e *Engine) Roots() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.roots...)
}

// Prompts returns the task specs the engine has received, in order.
func (e *Engine) Prompts() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.prompts...)
}

func (g *ContentGate) Inputs() []worker.WorkflowGateInput {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]worker.WorkflowGateInput(nil), g.inputs...)
}
