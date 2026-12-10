package mcp_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type managedIngressEngine struct {
	root, model, prompt string
	calls               int
	cancel              context.CancelFunc
	fail                bool
}

func (e *managedIngressEngine) Execute(ctx context.Context, lease coreexecutor.TaskLease, workspace *coreexecutor.Workspace) (gate.StageOutput, error) {
	e.calls++
	e.root, e.model, e.prompt = workspace.RootDir, lease.Contract.Model, string(lease.TaskSpec)
	if e.cancel != nil {
		e.cancel()
		return gate.StageOutput{}, ctx.Err()
	}
	if e.fail {
		return gate.StageOutput{}, errors.New("fixture execution failed")
	}
	result := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", `i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done; printf 'fixture delivery\n' >> result.txt; exec git -c maintenance.auto=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam fixture`}, Dir: workspace.RootDir, Timeout: 10 * time.Second, WaitDelay: time.Second})
	if result.Err != nil {
		tail := func(text string) string {
			const limit = 2048
			if len(text) > limit {
				return text[len(text)-limit:]
			}
			return text
		}
		result.Err = fmt.Errorf("fixture subprocess failed: class=%d exit_code=%d ErrWaitDelay=%t: %w; stderr_tail=%q stdout_tail=%q", result.Class, result.ExitCode, errors.Is(result.Err, exec.ErrWaitDelay), result.Err, tail(result.Stderr), tail(result.Stdout))
	}
	return gate.StageOutput{Stage: "work", Data: "fixture delivery committed"}, result.Err
}
func ingressGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}
func managedAdhocFixture(t *testing.T) (string, *dispatch.AdhocDeps, *managedIngressEngine) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a Unix process group")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ingressGit(t, root, "init", "-q")
	for name, content := range map[string]string{"result.txt": "", ".gitignore": ".weft/daemon.db*\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ingressGit(t, root, "add", ".")
	ingressGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	engine := &managedIngressEngine{}
	deps := &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: runcomposition.NewCapabilities(nil), EngineFactory: func(string) (coreexecutor.RuntimeEngine, error) { return engine, nil }, LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second}}
	return root, deps, engine
}
func TestAdhocEnqueueManagedOutcome(t *testing.T) {
	root, adhoc, engine := managedAdhocFixture(t)
	sessions := &sessionFakeBeginner{}
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: adhoc, WorkSessionBeginner: sessions, ModelValidator: &enqueueTestModelValidator{models: []string{"fixture-model"}}})
	result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "placement": "adhoc", "prompt": "inspect fixture", "executor": "fixture-engine", "model": "fixture-model", "root": root})
	if result.IsError {
		t.Fatal(daemonResultText(t, result))
	}
	var outcome mcp.AdhocDispatchResult
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &outcome); err != nil {
		t.Fatal(err)
	}
	if outcome.Placement != "adhoc" || outcome.RunID == "" || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Result == nil {
		t.Fatalf("missing admitted single-shot delivery: %+v", outcome)
	}
	if engine.calls != 1 || engine.root == root || engine.model != "fixture-model" || !strings.Contains(engine.prompt, "inspect fixture") {
		t.Fatalf("engine did not receive managed input: %+v", engine)
	}
	if _, err := os.Stat(engine.root); !os.IsNotExist(err) {
		t.Fatalf("completed workspace not removed: %v", err)
	}
	if sessions.beginCalls.Load() != 0 || sessions.endCalls.Load() != 0 {
		t.Fatal("taskless invocation used plugin work sessions")
	}
	if head := ingressGit(t, root, "rev-parse", outcome.Result.RefName); head != outcome.Result.HeadCommit {
		t.Fatalf("result no longer reachable: %s", head)
	}
	if content := ingressGit(t, root, "show", outcome.Result.HeadCommit+":result.txt"); content != "fixture delivery" {
		t.Fatalf("missing committed delivery: %q", content)
	}
	if content, err := os.ReadFile(filepath.Join(root, "result.txt")); err != nil || len(content) != 0 {
		t.Fatalf("live checkout changed: %s %v", content, err)
	}
}
func TestAdhocEnqueueRefusesInvalidInputBeforeEngine(t *testing.T) {
	for _, input := range []map[string]any{
		{"placement": "unknown"}, {"placement": true}, {"placement": ""},
		{"placement": "adhoc", "prompt": "inspect", "root": "/not-the-source"},
		{"placement": "adhoc", "prompt": "inspect", "model": "unlisted-model"},
		{"placement": "adhoc"},
	} {
		t.Run(strings.ReplaceAll(strings.TrimSpace(strings.Join([]string{toIngressJSON(t, input)}, "")), "/", "_"), func(t *testing.T) {
			root, adhoc, engine := managedAdhocFixture(t)
			tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: adhoc, ModelValidator: &enqueueTestModelValidator{models: []string{"fixture-model"}}})
			input["action"] = "enqueue"
			input["executor"] = "fixture-engine"
			result := callDaemonTool(t, tool, input)
			if !result.IsError || engine.calls != 0 {
				t.Fatalf("invalid input ran: %s %+v", daemonResultText(t, result), engine)
			}
		})
	}
}
func toIngressJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func TestAdhocEnqueuePreservesRefusedObservation(t *testing.T) {
	root, adhoc, _ := managedAdhocFixture(t)
	adhoc.WorkflowBuilder = func(coreexecutor.TaskSource, worker.EngineFactory, coreexecutor.Provisioner) *worker.WorkflowRunner {
		return nil
	}
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: adhoc})
	result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "placement": "adhoc", "prompt": "inspect", "executor": "fixture-engine"})
	text := daemonResultText(t, result)
	var outcome mcp.AdhocDispatchResult
	if err := json.Unmarshal([]byte(text), &outcome); err != nil {
		t.Fatal(err)
	}
	if !result.IsError || outcome.RunID == "" || outcome.Observation == nil || outcome.Observation.Terminal.Attempted || !strings.Contains(outcome.Error, "managed gate input requires workflow runner") {
		t.Fatalf("refusal discarded or fabricated terminal: %s", text)
	}
}
func TestAdhocEnqueueCancelledReportsInvocation(t *testing.T) {
	root, adhoc, engine := managedAdhocFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine.cancel = cancel
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: adhoc})
	result := callDaemonToolWithCtx(t, tool, ctx, map[string]any{"action": "enqueue", "placement": "adhoc", "prompt": "inspect", "executor": "fixture-engine"})
	if !result.IsError || engine.calls != 1 || !strings.Contains(daemonResultText(t, result), `"run_id"`) {
		t.Fatalf("cancellation lost invocation: %s", daemonResultText(t, result))
	}
}

func TestAdhocEnqueueFailureReportsOnce(t *testing.T) {
	root, adhoc, engine := managedAdhocFixture(t)
	engine.fail = true
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: adhoc})
	result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "placement": "adhoc", "prompt": "inspect", "executor": "fixture-engine"})
	var outcome mcp.AdhocDispatchResult
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &outcome); err != nil {
		t.Fatal(err)
	}
	if !result.IsError || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Observation.Terminal.Kind != coreexecutor.TerminalReportFail {
		t.Fatalf("failed invocation not reported honestly: %s", daemonResultText(t, result))
	}
	terminals := 0
	for _, receipt := range outcome.Observation.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			terminals++
		}
	}
	if terminals != 1 || engine.calls != 1 {
		t.Fatalf("duplicate terminal or engine: %d %d", terminals, engine.calls)
	}
}

func TestAdhocWorkflowTerminalFailureIsMCPError(t *testing.T) {
	root, adhoc, engine := managedAdhocFixture(t)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	yaml := `process: {name: failure-fixture}
initial: work
states:
 - {name: work, executor_action: implement}
 - {name: failed, terminal: true, terminal_kind: failure}
transitions:
 - {from: work, to: [failed]}
`
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: adhoc, ProcessResolver: resolver})
	result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "placement": "adhoc", "prompt": "fixture", "executor": "fixture-engine"})
	var outcome mcp.AdhocDispatchResult
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &outcome); err != nil {
		t.Fatalf("fixture outcome: %v body=%s", err, daemonResultText(t, result))
	}
	if !result.IsError || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Observation.Terminal.Kind != coreexecutor.TerminalReportFail || !strings.Contains(outcome.Error, worker.WorkflowTerminalFailureReason) || engine.calls != 1 {
		t.Fatalf("workflow failure hidden: %s", daemonResultText(t, result))
	}
}

func TestAdhocReferenceTasklessMCPLazyContinuity(t *testing.T) {
	root, deps, engine := managedAdhocFixture(t)
	resolved, err := adhocstate.Resolve(t.Context(), deps.RuntimeInputs, root)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Runtime {
		t.Fatalf("fixture source must be non-project: %+v", resolved)
	}
	path := filepath.Join(resolved.StoreRoot, ".weft", "daemon.db")
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: root, Adhoc: deps})
	// Ordinary construction must initialize no authority: neither the source
	// .weft nor the keyed runtime store may exist before the first invoke.
	if _, err := os.Stat(filepath.Join(root, ".weft")); !os.IsNotExist(err) {
		t.Fatalf("ordinary tool construction created the source .weft: %v", err)
	}
	if _, err := os.Stat(resolved.StoreRoot); !os.IsNotExist(err) {
		t.Fatalf("ordinary tool construction created the keyed runtime store: %v", err)
	}
	invoke := func(prompt string) *gomcp.CallToolResult {
		return callDaemonTool(t, tool, map[string]any{"action": "enqueue", "placement": "adhoc", "prompt": prompt, "executor": "fixture-engine"})
	}
	first := invoke("first taskless activation")
	if first.IsError {
		t.Fatal(daemonResultText(t, first))
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var previous []byte
	if err = db.QueryRow(`SELECT head FROM adhoc_continuity WHERE id=1`).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	if second := invoke("second taskless activation"); second.IsError {
		t.Fatal(daemonResultText(t, second))
	}
	calls := engine.calls
	if _, err = db.Exec(`UPDATE adhoc_continuity SET head=? WHERE id=1`, previous); err != nil {
		t.Fatal(err)
	}
	refused := invoke("taskless use after rollback")
	if !refused.IsError || !strings.Contains(daemonResultText(t, refused), "adhoc_reference_journal_rollback") {
		t.Fatalf("taskless use bypassed full witness validation: %s", daemonResultText(t, refused))
	}
	if engine.calls != calls {
		t.Fatal("rollback refusal happened after engine effect")
	}
}
