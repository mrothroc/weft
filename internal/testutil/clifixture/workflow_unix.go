//go:build darwin || linux

package clifixture

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const Workflow = `process: {name: cli-fixture}
initial: first
states:
 - {name: first, executor_action: implement}
 - {name: second, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [second]}
 - {from: second, to: [done]}
gate_bindings:
 - {transition: {from: first, to: second}, gate: fixture_check, auto: true, on_unavailable: fail}
 - {transition: {from: second, to: done}, gate: fixture_check, auto: true, on_unavailable: fail}
gates: {fixture_check: {}}
`

func Commit(ctx context.Context, ws *executor.Workspace) (gate.StageOutput, error) {
	r := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", `i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done; printf 'fixture stage\n' >> result.txt; exec git -c maintenance.auto=false -c commit.gpgsign=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam fixture`}, Dir: ws.RootDir, Timeout: 10 * time.Second, WaitDelay: time.Second})
	return gate.StageOutput{Stage: "work", Data: "fixture committed"}, r.Err
}

func Evaluate(names []string, out gate.StageOutput, unavailable bool) (*gate.RunResult, error) {
	input, ok := out.Data.(worker.WorkflowGateInput)
	if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil {
		return nil, errors.New("fixture gate missing managed input")
	}
	if unavailable {
		return nil, &gate.EvaluationError{Reason: "provider_unavailable"}
	}
	r := &gate.RunResult{Accepted: true}
	for _, name := range names {
		if name != "fixture_check" {
			return nil, errors.New("unexpected production gate")
		}
		r.Merge(gate.GateResult{GateName: name, Passed: true, Violations: []gate.Violation{{Type: "fixture_finding", Severity: "INFO", Description: "fixture observation"}}})
	}
	return r, nil
}

type Engine struct {
	Calls         int
	Roots, Models []string
	Second        chan struct{}
	Outcome       string
	Cancel        context.CancelFunc
}

func (e *Engine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.Calls++
	e.Roots = append(e.Roots, ws.RootDir)
	e.Models = append(e.Models, lease.Contract.Model)
	if e.Calls == 2 && e.Second != nil {
		select {
		case <-e.Second:
		case <-ctx.Done():
			return gate.StageOutput{}, ctx.Err()
		}
	}
	switch e.Outcome {
	case "failed":
		return gate.StageOutput{}, errors.New("fixture engine failure")
	case "escalated":
		return gate.StageOutput{}, &executor.EscalationError{Question: "fixture human decision"}
	case "interrupted":
		e.Cancel()
		return gate.StageOutput{}, ctx.Err()
	}
	return Commit(ctx, ws)
}

type Gate struct {
	Calls       int
	Unavailable bool
}

func (g *Gate) RunGates(_ context.Context, names []string, out gate.StageOutput) (*gate.RunResult, error) {
	g.Calls++
	return Evaluate(names, out, g.Unavailable)
}

func Git(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func SetupWorkflow(t *testing.T, engine executor.RuntimeEngine, gates executor.GateRunnerIface) (string, *dispatch.AdhocDeps, mcp.DaemonToolDeps) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	Git(t, root, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"result.txt": "", ".gitignore": ".weft/daemon.db*\n", ".weft/project-root": "", ".weft/process.yaml": Workflow} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	Git(t, root, "add", ".")
	Git(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	a := &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second}}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return root, a, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: a, ProcessResolver: resolver}
}
