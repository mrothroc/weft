//go:build unix

package gateevidence_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/verificationbudget"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

func runEvidenceBlock(payload string) string {
	return "<weft-no-change>\n" + payload + "\n</weft-no-change>"
}

func runEvidenceEnvironment(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GOWORK", "off")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "absent-gitconfig"))
}

func runEvidenceWrite(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil { // #nosec G703 -- fixed fixture paths below t.TempDir.
		t.Fatal(err)
	}
}

// The registered generator is real and prepared before timed gate execution.
// Its relative command also works in the separately allocated managed tree.
func runEvidenceSource(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	runEvidenceWrite(t, root, "go.mod", "module example.invalid/run-evidence\n\ngo 1.24.0\n")
	runEvidenceWrite(t, root, "answer.go", "package answer\nconst Answer = 1\n")
	runEvidenceWrite(t, root, "answer_test.go", "package answer\nimport \"testing\"\nfunc TestAnswer(t *testing.T) { if Answer != 1 { t.Fatal(Answer) } }\n")
	runEvidenceWrite(t, root, "result/answer.txt", "initial answer\n")
	docregionstest.WriteGenerator(t, root, "tools/generate-doc.sh", "#!/bin/sh\nprintf 'current\\n'\n")
	runEvidenceWrite(t, root, ".weft/doc-generators.yaml", `version: 1
generators:
  proof:
    command: [/bin/sh, tools/generate-doc.sh]
    description: run evidence fixture
    target: docs/proof.md
    timeout: 5s
`)
	runEvidenceWrite(t, root, "docs/proof.md", "<!-- weft:generated id=proof -->\ncurrent\n<!-- /weft:generated id=proof -->\n")
	return root
}

func runEvidenceGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...) // #nosec G204 -- fixture Git args and t.TempDir root.
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func runEvidenceCommit(t *testing.T, root, message string) {
	t.Helper()
	runEvidenceGit(t, root, "add", ".")
	runEvidenceGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", message)
}

func runEvidenceInitializeGit(t *testing.T, root string, ahead bool) {
	t.Helper()
	runEvidenceGit(t, root, "init", "-q", "-b", "main")
	runEvidenceCommit(t, root, "initial fixture")
	if ahead {
		runEvidenceGit(t, root, "checkout", "-qb", "source-ahead")
		runEvidenceWrite(t, root, "result/answer.txt", "already correct at allocation\n")
		runEvidenceCommit(t, root, "pre-existing source work")
	}
}

type runEvidenceReporter struct {
	complete, fail, escalate int
	last                     executor.RunResult
	escalations              []executor.EscalationEvent
	evaluations              []executor.GateEvaluationRecord
}

func (*runEvidenceReporter) AckTask(context.Context, string) error               { return nil }
func (*runEvidenceReporter) Progress(context.Context, string, int, string) error { return nil }
func (r *runEvidenceReporter) Complete(_ context.Context, _ string, result executor.RunResult) error {
	r.complete++
	r.last = result
	return nil
}
func (r *runEvidenceReporter) Fail(context.Context, string, string) error {
	r.fail++
	return nil
}
func (r *runEvidenceReporter) Escalate(_ context.Context, _ string, event executor.EscalationEvent) error {
	r.escalate++
	r.escalations = append(r.escalations, event)
	return nil
}
func (*runEvidenceReporter) EnterWorkflowState(context.Context, string, string, string) error {
	return nil
}
func (r *runEvidenceReporter) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	r.evaluations = append(r.evaluations, record)
	return nil
}

type runEvidenceEngine struct {
	t          *testing.T
	base       string
	artifact   string
	change     bool
	root, head string
}

func (e *runEvidenceEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.root = ws.RootDir
	if ws.ManagedIdentity == nil || ws.ManagedIdentity.BaseCommit != e.base {
		return gate.StageOutput{}, fmt.Errorf("fixture was not allocated from its pinned managed base")
	}
	if got := runEvidenceGit(e.t, ws.RootDir, "rev-parse", "HEAD"); got != e.base {
		return gate.StageOutput{}, fmt.Errorf("fixture start head %s differs from base %s", got, e.base)
	}
	if e.change {
		runEvidenceWrite(e.t, ws.RootDir, "result/answer.txt", "changed by this acquisition\n")
		runEvidenceCommit(e.t, ws.RootDir, "executor result")
	}
	e.head = runEvidenceGit(e.t, ws.RootDir, "rev-parse", "HEAD")
	return gate.StageOutput{Stage: "execute", Data: e.artifact}, nil
}

type runEvidenceProtocolRunner struct {
	handler     pluginserver.MethodHandler
	calls       int
	result      gate.GateResult
	results     []gate.GateResult
	err         error
	input       map[string]json.RawMessage
	complete    executor.RunResult
	evaluations []executor.GateEvaluationRecord
}

// runEvidenceWatchdog bounds a stuck fixture run at the maximum declared
// verification evaluation budget. It is never shorter than the plan budget a
// fixture declares for real build or test work, unlike a fixed 30-second
// wall clock, and it excludes the gate request deadline's admission and
// response allowances so fixture cancellation stays independent of that
// deadline.
const runEvidenceWatchdog = verificationbudget.Maximum

func runEvidenceWorkflowContext(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	watchdog := time.AfterFunc(runEvidenceWatchdog, cancel)
	t.Cleanup(func() { watchdog.Stop() })
	return ctx
}

func TestRunEvidenceRequestDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := runEvidenceWorkflowContext(t)
		runner := runEvidenceProtocolRunner{handler: func(request context.Context, _ json.RawMessage) (json.RawMessage, error) {
			deadline, ok := request.Deadline()
			want := transport.GateRequestLimit(verificationbudget.Maximum)
			if !ok || time.Until(deadline) != want {
				t.Fatalf("verification request deadline = %v, want %v", deadline, time.Now().Add(want))
			}
			time.Sleep(verificationbudget.Maximum)
			synctest.Wait()
			return nil, request.Err()
		}}
		if _, err := runner.RunGates(ctx, []string{gatecatalog.Verification}, gate.StageOutput{}); err != context.Canceled {
			t.Fatalf("fixture watchdog returned %v, want cancellation", err)
		}
	})
}

func (r *runEvidenceProtocolRunner) RunGates(ctx context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	r.calls++
	if len(names) != 1 {
		return nil, fmt.Errorf("fixture expected one actual bound gate, got %v", names)
	}
	raw, err := json.Marshal(output.Data)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &r.input); err != nil {
		return nil, err
	}
	params, err := json.Marshal(map[string]string{"gate_name": names[0], "evidence_json": string(raw)})
	if err != nil {
		return nil, err
	}
	// Direct registry dispatch bypasses the host transport. Start its request
	// clock here using the same declaration that generates the manifest.
	for _, entry := range gatecatalog.Entries {
		if entry.Name == names[0] && entry.EvaluationTimeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, transport.GateRequestLimit(entry.EvaluationTimeout))
			defer cancel()
			break
		}
	}
	response, err := r.handler(ctx, params)
	r.err = err
	if err != nil {
		return nil, err
	}
	decoded, err := plugin.DecodeGateResult(names[0], "gates", response)
	if err != nil {
		return nil, err
	}
	r.result, _, err = pluginruntime.GateResultFromNeutralResult(names[0], decoded)
	if err != nil {
		return nil, err
	}
	r.results = append(r.results, r.result)
	result := &gate.RunResult{Accepted: true}
	result.Merge(r.result)
	return result, nil
}

func withEvidenceFixtureGrant(ctx context.Context, lease *executor.TaskLease) context.Context {
	binding := executor.LeaseBinding{Run: lease.Run, TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: executor.ProvisionOptsFromLease(*lease).Lease}
	return executor.WithManagedEntryCheck(executor.WithLeaseBinding(ctx, binding), context.Cause)
}

func runEvidenceManaged(t *testing.T, name, artifact string, change bool, acceptance ...string) (*runEvidenceProtocolRunner, error) {
	t.Helper()
	return runEvidenceManagedAtPlacement(t, "pool", name, artifact, change, acceptance...)
}

func runEvidenceManagedAtPlacement(t *testing.T, placement, name, artifact string, change bool, acceptance ...string) (*runEvidenceProtocolRunner, error) {
	t.Helper()
	return runEvidenceManagedWithSource(t, placement, name, artifact, change, nil, acceptance...)
}

func runEvidenceManagedWithSource(t *testing.T, placement, name, artifact string, change bool, setup func(string), acceptance ...string) (*runEvidenceProtocolRunner, error) {
	t.Helper()
	return runEvidenceStore(t, placement, name, artifact, change, setup, false, acceptance...)
}

type privateEvidenceProvisioner struct {
	executor.LeaseWorkspaceProvisioner
}

func (p privateEvidenceProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err == nil {
		ws.BindPrivateDelivery(func(ctx context.Context, deliver func(context.Context) error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return deliver(ctx)
		})
	}
	return ws, err
}

func runEvidenceStore(t *testing.T, placement, name, artifact string, change bool, setup func(string), private bool, acceptance ...string) (*runEvidenceProtocolRunner, error) {
	t.Helper()
	source := runEvidenceSource(t)
	if setup != nil {
		setup(source)
	}
	runEvidenceInitializeGit(t, source, true)
	base := runEvidenceGit(t, source, "rev-parse", "HEAD")
	ref := executor.LeaseRef{Token: "fixture-grant", Generation: "1"}
	baseDir := t.TempDir()
	if err := os.Chmod(baseDir, 0700); err != nil {
		t.Fatal(err)
	}
	plugin := gatePlugin(t, source)
	if private {
		layout, err := plugin.RuntimeInputs().Layout()
		if err != nil {
			t.Fatal(err)
		}
		baseDir = layout.Workspaces()
	}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		PrivateStore: private,
		BaseDir:      baseDir, SourceRoot: source,
		Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Minute, ServerTime: time.Now().UTC()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if private {
		provider = privateEvidenceProvisioner{provider.(executor.LeaseWorkspaceProvisioner)}
	}
	engine := &runEvidenceEngine{t: t, base: base, artifact: artifact, change: change}
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterGateHandlers(registry, plugin)
	protocol := &runEvidenceProtocolRunner{handler: func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if private {
			// This fixture exercises workspace and evidence binding. Native process
			// census is covered by the verification gate fixtures.
			ctx = execproc.WithProcessIdentityProbe(ctx, adhoctest.SnapshotDrainProbe{})
		}
		return registry.HandleRequest(ctx, "run-evidence-fixture", "gates", "evaluate", params)
	}}
	lease := &executor.TaskLease{
		Run:    executor.RunBinding{RunID: "fixture-run", Attempt: 1, Placement: placement, DispatchedAt: time.Now().UTC(), Lease: ref},
		TaskID: "fixture-entity", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, RequiredEngine: "fixture",
		TaskSpec: json.RawMessage(`{"task":{"title":"Inspect answer","acceptance":"Investigate result/answer.txt; a correct existing answer needs no modification."}}`),
		Contract: executor.TaskContract{RepoURL: source},
		Workflow: &executor.WorkflowSpec{ProcessYAML: fmt.Sprintf(`process: {name: evidence-fixture}
initial: work
states:
 - {name: work, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work, to: [done]}
gates: {%s: {}}
gate_bindings:
 - {transition: {from: work, to: done}, gate: %s, auto: true}
`, name, name)},
	}
	if len(acceptance) > 0 {
		lease.TaskSpec, err = json.Marshal(map[string]any{"task": map[string]string{"title": "Inspect behavior", "acceptance_criteria": acceptance[0]}})
		if err != nil {
			t.Fatal(err)
		}
	}
	reporter := &runEvidenceReporter{}
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	runner := coreworker.NewWorkflowRunner(reporter, factory, provider, protocol)
	if len(acceptance) > 0 {
		runner.SetPromptContextExtractor(workflow.NewPromptContextExtractor())
	}
	ctx := runEvidenceWorkflowContext(t)
	if private {
		ctx = executor.WithAttemptDrain(execproc.WithProcessIdentityProbe(ctx, adhoctest.SnapshotDrainProbe{}))
	}
	runErr := runner.RunWorkflow(withEvidenceFixtureGrant(ctx, lease), lease)
	if protocol.calls != 1 {
		t.Fatalf("gate fixture did not evaluate exactly once: calls=%d runErr=%v", protocol.calls, runErr)
	}
	if engine.root == source || engine.root == "" || (engine.head != base) != change {
		t.Fatalf("wrong managed engine root/delta: root=%q source=%q base=%s head=%s change=%t", engine.root, source, base, engine.head, change)
	}
	if got := runEvidenceGit(t, source, "status", "--porcelain"); got != "" {
		t.Fatalf("source checkout was dirtied by managed run: %s", got)
	}
	protocol.complete = reporter.last
	protocol.evaluations = reporter.evaluations
	return protocol, runErr
}

type runEvidenceLocalRunner interface {
	RunLocal(context.Context, string, gate.StageOutput) (*gate.GateResult, error)
	AsLocalGateFunc() process.LocalGateFunc
}

func runEvidenceStandalone(t *testing.T, name, surface, root string) gate.GateResult {
	t.Helper()
	input := coreworker.WorkflowGateInput{Root: root}
	if surface == "protocol" {
		observed := &runEvidenceProtocolRunner{handler: gateEvaluateHandler(t, root)}
		if _, err := observed.RunGates(t.Context(), []string{name}, gate.StageOutput{Data: input}); err != nil {
			t.Fatalf("standalone fixture failed before verdict: %v", err)
		}
		return observed.result
	}
	if surface == "typed" {
		result, err := gateRegistry(t, root)[name].Check(t.Context(), gate.StageOutput{Data: input})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	var runner runEvidenceLocalRunner = runtimegates.NewVerificationGateRunner(root)
	if name == "acceptance_check" {
		runner = runtimegates.NewAcceptanceCheckGateRunner(root)
	}
	if surface == "local" {
		result, err := runner.RunLocal(t.Context(), name, gate.StageOutput{Data: input})
		if err != nil || result == nil {
			t.Fatalf("standalone local runner returned no verdict: %v", err)
		}
		return *result
	}
	result, handled, err := runner.AsLocalGateFunc()(t.Context(), name, input)
	if err != nil || !handled || result == nil {
		t.Fatalf("standalone orchestrator returned no handled verdict: handled=%t err=%v", handled, err)
	}
	return gate.GateResult{
		Passed: result.Passed, GateName: result.GateName, Reason: result.Reason,
		EvaluationSkipped: result.EvaluationSkipped, Violations: result.Violations,
	}
}
