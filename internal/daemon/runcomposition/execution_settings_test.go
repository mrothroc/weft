//go:build unix

package runcomposition_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor/builtins"
	hostprocess "wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/nativecapture"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestPoolExecutionRefusalPreventsFreshRun(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "native-fixture")
	capture := filepath.Join(root, "argv")
	script := `#!/bin/sh
set -eu
printf '%s\000' "$@" >> "${0%/*}/argv"
cat >/dev/null
printf '%s\n' 'fixture complete'
`
	executortest.WriteFakeEngine(t, binary, script)
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("codex", codex.NewWorkerAdapterFactory(executor.VerbosityQuiet, func(string) (string, error) { return binary, nil }))
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", Model: "fixture", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	factory := runcomposition.EngineFactoryFromRegistry(registry)
	source := &executionSource{}
	provisioner := &executionProvisioner{root: root}
	runner := (runcomposition.Capabilities{Prompts: worker.DefaultPromptContextExtractor()}).Workflow(source, factory, provisioner)
	workflow := "process: {name: opaque}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: {session_affinity: alpha}\n  - name: beta\n    executor_action: apply\n    execution: {session_affinity: alpha}\n  - name: omega\n    terminal: true\n    terminal_kind: success\ntransitions:\n  - {from: alpha, to: [beta]}\n  - {from: beta, to: [omega]}\n"
	lease := executor.TaskLease{Run: executor.RunBinding{Placement: "pool"}, TaskID: "fixture", LeaseToken: "fixture", RequiredEngine: "native", TaskSpec: []byte(`{"task":{"id":"fixture","description":"fixture prompt"}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: workflow, StartState: "alpha", TargetState: "omega"}}
	// Without the settings contract a pool lease cannot run the affinity it
	// declares, and must not fall back to fresh native sessions. The supported
	// pool path, with the provider's RunState writer and native resume, is
	// TestPoolTwoStageCodexAffinityGoldenArgv in the plugin server.
	err := runner.RunWorkflow(t.Context(), &lease)
	var refusal *executor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionContractUnsupported || refusal.State != "alpha" {
		t.Errorf("expected pool contract refusal; got %v", err)
	}
	if data, err := os.ReadFile(capture); !os.IsNotExist(err) {
		t.Errorf("pool invoked fresh native execution without resume: argv=%q error=%v", data, err)
	}
	if provisioner.calls != 0 {
		t.Errorf("pool provisioned before refusal: %d", provisioner.calls)
	}
	// A matching legacy workflow must reach both real adapter invocations.
	lease.Workflow.ProcessYAML = strings.ReplaceAll(workflow, "    execution: {session_affinity: alpha}\n", "")
	if err := runner.RunWorkflow(t.Context(), &lease); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	const invocation = "exec\x00-c\x00approval_policy=\"never\"\x00-c\x00sandbox_mode=\"workspace-write\"\x00-m\x00fixture\x00-\x00"
	if string(data) != invocation+invocation {
		t.Errorf("legacy control argv=%q; want two fresh invocations", data)
	}
}

type executionProvisioner struct {
	root  string
	calls int
}

func (p *executionProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	p.calls++
	return &executor.Workspace{RootDir: p.root}, nil
}
func (*executionProvisioner) Cleanup(context.Context, *executor.Workspace) error { return nil }

type executionSource struct{}

func (*executionSource) AckTask(context.Context, string) error                            { return nil }
func (*executionSource) Progress(context.Context, string, int, string) error              { return nil }
func (*executionSource) EnterWorkflowState(context.Context, string, string, string) error { return nil }
func (*executionSource) Complete(context.Context, string, executor.RunResult) error       { return nil }
func (*executionSource) Fail(context.Context, string, string) error                       { return nil }
func (*executionSource) Escalate(context.Context, string, executor.EscalationEvent) error { return nil }

const executionTwoStates = `process: {name: opaque, version: "1"}
initial: alpha
states:
 - {name: alpha, executor_action: compose, execution: {model: model-a, options: {effort: high}, session_affinity: alpha}}
 - {name: beta, executor_action: apply, execution: {model: model-b, options: {effort: medium}, session_affinity: alpha}}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
`

type nativeCompositionFixture struct {
	root, capture string
	deps          dispatch.Deps
	gates         *nativeCompositionGates
}
type nativeCompositionGates struct {
	calls       int
	rejectFirst bool
	after       func()
}

func (g *nativeCompositionGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	passed := !g.rejectFirst || g.calls > 1
	result := &gate.RunResult{Accepted: passed}
	for _, name := range names {
		result.Results = append(result.Results, gate.GateResult{GateName: name, Passed: passed})
	}
	if !passed {
		result.Violations = []gate.Violation{{Type: "correctness", Severity: "error", Description: "NEEDS_REVISION"}}
	}
	if g.after != nil {
		g.after()
	}
	return result, nil
}
func nativeCompositionGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, data)
	}
}
func nativeComposition(t *testing.T, workflow string) *nativeCompositionFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	capture := t.TempDir()
	runtime := filepath.Join(t.TempDir(), "runtime")
	if err = os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtime)
	nativeCompositionGit(t, root, "init", "-q")
	nativeCompositionGit(t, root, "config", "user.name", "Fixture")
	nativeCompositionGit(t, root, "config", "user.email", "fixture@example.invalid")
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".weft/daemon.db*\n.weft/run-sessions/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	nativeCompositionGit(t, root, "add", ".")
	nativeCompositionGit(t, root, "commit", "-qm", "initial")
	binaries := map[string]string{}
	for _, engine := range []string{"codex", "pi"} {
		binaries[engine] = nativecapture.NewNamedNativeCapture(t, capture, engine, `engine=`+engine+`
if [ -f "$WEFT_NATIVE_CAPTURE/effect-$n" ]; then . "$WEFT_NATIVE_CAPTURE/effect-$n"; fi
if [ "$engine" = codex ]; then
 printf '%s\n' '{"type":"thread.started","thread_id":"author-session"}' '{"type":"item.completed","item":{"type":"agent_message","text":"author-output"}}' '{"type":"turn.completed"}'
else
 session=''; model=''; id=review-session
 if [ -f "$WEFT_NATIVE_CAPTURE/collision" ]; then id=author-session; fi
 while [ "$#" -gt 0 ]; do
  case "$1" in --session) session="$2"; shift;; --model) model="$2"; shift;; esac
  shift
 done
 if [ -n "$session" ]; then
  if [ ! -s "$session" ]; then printf '{"type":"session","version":3,"id":"%s","timestamp":"2026-10-20T00:00:00.000Z","cwd":"%s"}\n' "$id" "$PWD" > "$session"; fi
  printf '{"type":"model_change","provider":"fixture","modelId":"%s"}\n' "${model%:*}" >> "$session"
 fi
`+executortest.PiStreamScript(executortest.PiSuccess("isolated-output"))+`fi
`)
	}
	registry := iexecutor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{Surface: builtins.SurfaceWorker, Verbosity: executor.VerbosityQuiet, LookPath: func(name string) (string, error) { return binaries[name], nil }})
	if err = registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", Model: "base-model", MaxConcurrent: 1}, {Name: "aux", Adapter: "pi", Model: "pi-base", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	resolver, err := hostprocess.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	gates := &nativeCompositionGates{}
	caps := runcomposition.Capabilities{Gates: gates, Prompts: worker.DefaultPromptContextExtractor()}
	deps := dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Registry: registry, BootConfig: dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{"native": {Adapter: "codex", Model: "base-model"}, "aux": {Adapter: "pi", Model: "pi-base"}}}, Adhoc: &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), ExecutionSettingsVersion: executor.ExecutionSettingsVersion, Capabilities: caps, EngineFactory: runcomposition.EngineFactoryFromRegistry(registry), LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second}}}
	return &nativeCompositionFixture{root, capture, deps, gates}
}
func (f *nativeCompositionFixture) run(t *testing.T) (dispatch.DispatchOutcome, error) {
	t.Helper()
	return dispatch.NewService(f.deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Executor: "native"}})
}
func (f *nativeCompositionFixture) argv(t *testing.T, engine string, n int) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.capture, fmt.Sprintf("%s-%d.argv", engine, n)))
	if err != nil {
		t.Fatalf("missing %s invocation %d: %v", engine, n, err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}
func (f *nativeCompositionFixture) grant(t *testing.T, n int) string {
	t.Helper()
	snapshot := gitfixture.ReadPrivateManagedSnapshot(t, f.root, filepath.Join(f.capture, fmt.Sprintf("codex-%d.git", n)))
	encoded, err := json.Marshal(snapshot.LeaseWriteDirectories())
	if err != nil {
		t.Fatal(err)
	}
	grant := "sandbox_workspace_write.writable_roots=" + string(encoded)
	return grant
}
func (f *nativeCompositionFixture) record(t *testing.T, id string) executor.RunState {
	t.Helper()
	// The source may be a non-project (a test removes .weft/process.yaml), so its
	// run state lives under the runtime root; resolve it the way production does.
	resolved, err := adhocstate.Resolve(t.Context(), f.deps.Adhoc.RuntimeInputs, f.root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(resolved.StoreRoot, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var data []byte
	if err = db.QueryRowContext(t.Context(), `SELECT state_json FROM run_states WHERE run_id=?`, id).Scan(&data); err != nil {
		t.Fatal(err)
	}
	var state executor.RunState
	if err = json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	return state
}
func assertNativeArgv(t *testing.T, got, want []string) {
	t.Helper()
	want = executortest.CodexDocsOnlyMCPOverride(t, codexTestBinary(t), want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv=%q want=%q", got, want)
	}
}

func codexTestBinary(t *testing.T) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}
func TestAdhocWorkflowExecutionTwoStateCodex(t *testing.T) {
	f := nativeComposition(t, executionTwoStates)
	out, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	assertNativeArgv(t, f.argv(t, "codex", 1), []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-a", "-c", `model_reasoning_effort="high"`, "-c", f.grant(t, 1), "--json", "-"})
	assertNativeArgv(t, f.argv(t, "codex", 2), []string{"exec", "resume", "author-session", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-b", "-c", `model_reasoning_effort="medium"`, "-c", f.grant(t, 2), "--json", "-"})
	state := f.record(t, out.RunID)
	if state.AffinitySessions["alpha"].SessionID != "author-session" || len(state.StageVisits) != 2 {
		t.Fatal(state)
	}
	if state.StageVisits[1].Output.Digest == "" {
		t.Fatal("stage output not retained")
	}
}
func TestAdhocWorkflowExecutionTwoStatePi(t *testing.T) {
	workflow := strings.ReplaceAll(executionTwoStates, "model: model-a, options: {effort: high}", "engine: aux, model: pi-a:high")
	workflow = strings.ReplaceAll(workflow, "model: model-b, options: {effort: medium}", "engine: aux, model: pi-b:medium")
	f := nativeComposition(t, workflow)
	out, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	a, b := f.argv(t, "pi", 1), f.argv(t, "pi", 2)
	if len(a) < 8 || len(b) < 8 {
		t.Fatal(a, b)
	}
	assertNativeArgv(t, a[:7], []string{"--mode", "json", "--model", "pi-a:high", "--session", a[5], "--"})
	assertNativeArgv(t, b[:7], []string{"--mode", "json", "--model", "pi-b:medium", "--session", a[5], "--"})
	if f.record(t, out.RunID).AffinitySessions["alpha"].SessionID != "review-session" {
		t.Fatal("pi native session not persisted")
	}
}
func threeStageExecutionWorkflow() string {
	return strings.ReplaceAll(strings.ReplaceAll(executionTwoStates, " - {name: beta,", " - {name: gamma, executor_action: inspect, execution: {engine: aux, model: pi-review:high}}\n - {name: beta,"), " - {from: alpha, to: [beta]}", " - {from: alpha, to: [gamma]}\n - {from: gamma, to: [beta]}")
}
func TestAdhocWorkflowExecutionDeclaredAffinityAcrossEngine(t *testing.T) {
	f := nativeComposition(t, threeStageExecutionWorkflow())
	out, err := f.run(t)
	if err != nil {
		t.Fatalf("declared affinity dispatch: %v", err)
	}
	assertNativeArgv(t, f.argv(t, "codex", 1), []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-a", "-c", `model_reasoning_effort="high"`, "-c", f.grant(t, 1), "--json", "-"})
	assertNativeArgv(t, f.argv(t, "codex", 2), []string{"exec", "resume", "author-session", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-b", "-c", `model_reasoning_effort="medium"`, "-c", f.grant(t, 2), "--json", "-"})
	state := f.record(t, out.RunID)
	if len(state.StageVisits) != 3 || state.StageVisits[1].Session.SessionID != "review-session" || state.AffinitySessions["alpha"].SessionID != "author-session" {
		t.Fatalf("isolated visit overwrote affinity: %+v", state)
	}
	if strings.Contains(strings.Join(f.argv(t, "codex", 2), " "), "review-session") {
		t.Fatal("review session resumed")
	}
}
func TestWorkflowAffinityRevisionReentry(t *testing.T) {
	wf := executionTwoStates + "gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: inspect, auto: true}\ngates: {inspect: {}}\n"
	f := nativeComposition(t, wf)
	f.gates.rejectFirst = true
	out, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	assertNativeArgv(t, f.argv(t, "codex", 1), []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-a", "-c", `model_reasoning_effort="high"`, "-c", f.grant(t, 1), "--json", "-"})
	argv := f.argv(t, "codex", 2)
	assertNativeArgv(t, argv, []string{"exec", "resume", "author-session", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-a", "-c", `model_reasoning_effort="high"`, "-c", f.grant(t, 2), "--json", "-"})
	assertNativeArgv(t, f.argv(t, "codex", 3), []string{"exec", "resume", "author-session", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-b", "-c", `model_reasoning_effort="medium"`, "-c", f.grant(t, 3), "--json", "-"})
	if len(f.record(t, out.RunID).StageVisits) != 3 || f.gates.calls != 2 {
		t.Fatal("revision did not revisit author session", f.gates.calls)
	}
}
func assertSessionEscalation(t *testing.T, out dispatch.DispatchOutcome, err error, reason string) {
	t.Helper()
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportEscalate {
		t.Fatalf("expected single %s escalation: %+v %v", reason, out.Observation, err)
	}
	count := 0
	found := false
	for _, r := range out.Observation.Events {
		if r.Event != nil && r.Event.Kind == "terminal_outcome" {
			count++
			found = strings.Contains(string(r.Event.Payload), reason)
		}
	}
	if count != 1 || !found {
		t.Fatalf("missing %s terminal: %+v", reason, out.Observation.Events)
	}
}
func TestWorkflowIndependentIdentityRequired(t *testing.T) {
	wf := strings.Replace(threeStageExecutionWorkflow(), "engine: aux, model: pi-review:high", "engine: aux, model: pi-review:high, independent_of: alpha", 1)
	f := nativeComposition(t, wf)
	out, err := f.run(t)
	assertSessionEscalation(t, out, err, "STAGE_IDENTITY_UNAVAILABLE")
	if _, err = os.Stat(filepath.Join(f.capture, "pi-1.argv")); !os.IsNotExist(err) {
		t.Fatal("unavailable independent identity invoked engine", err)
	}
}
func TestAdhocWorkflowMissingAffinityEscalates(t *testing.T) {
	f := nativeComposition(t, strings.Replace(strings.Replace(executionTwoStates, "initial: alpha", "initial: beta", 1), "from: beta, to: [omega]", "from: beta, to: [omega, alpha]", 1))
	out, err := f.run(t)
	assertSessionEscalation(t, out, err, "SESSION_AFFINITY_MISSING")
	if _, err = os.Stat(filepath.Join(f.capture, "codex-1.argv")); !os.IsNotExist(err) {
		t.Fatal("missing affinity invoked fresh engine", err)
	}
}
func TestAdhocWorkflowResumeFailureEscalates(t *testing.T) {
	wf := strings.ReplaceAll(executionTwoStates, "model: model-a, options: {effort: high}", "engine: aux, model: pi-a:high")
	wf = strings.ReplaceAll(wf, "model: model-b, options: {effort: medium}", "engine: aux, model: pi-b:medium")
	wf += "gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: inspect, auto: true}\ngates: {inspect: {}}\n"
	f := nativeComposition(t, wf)
	f.gates.after = func() {
		matches, err := filepath.Glob(filepath.Join(f.root, ".weft", "run-sessions", "*", "*.jsonl"))
		if err != nil {
			t.Error(err)
		}
		for _, path := range matches {
			if err = os.Remove(path); err != nil {
				t.Error(err)
			}
		}
	}
	out, err := f.run(t)
	assertSessionEscalation(t, out, err, "SESSION_RESUME_UNAVAILABLE")
	if _, err = os.Stat(filepath.Join(f.capture, "pi-2.argv")); !os.IsNotExist(err) {
		t.Fatal("missing native file launched replacement", err)
	}
}

func TestDaemonOptionsReachAdhocAdapter(t *testing.T) {
	workflow := strings.ReplaceAll(strings.ReplaceAll(executionTwoStates, ", options: {effort: high}", ""), ", options: {effort: medium}", "")
	f := nativeComposition(t, workflow)
	configPath := filepath.Join(t.TempDir(), "daemon.yaml")
	if err := os.WriteFile(configPath, []byte("executors:\n - {name: native, adapter: codex, model: daemon-model, options: {effort: low}, max_concurrent: 1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := daemon.LoadConfigFile(configPath, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	f.deps.ConfigSource = func() (dispatch.ConfigSnapshot, error) {
		reads++
		return dispatch.ConfigSnapshot{ExecutorDefaults: config.ExecutionDefaults()}, nil
	}
	service := dispatch.NewService(f.deps)
	cfg, err := service.SnapshotConfig()
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := service.PrepareDispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Root: f.root, Executor: "native"}}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	config.Executors[0].Options["effort"] = "high"
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatalf("snapshot reads=%d", reads)
	}
	assertNativeArgv(t, f.argv(t, "codex", 1), []string{"exec", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-a", "-c", `model_reasoning_effort="low"`, "-c", f.grant(t, 1), "--json", "-"})
	assertNativeArgv(t, f.argv(t, "codex", 2), []string{"exec", "resume", "author-session", "-c", `approval_policy="never"`, "-c", `sandbox_mode="workspace-write"`, "-m", "model-b", "-c", `model_reasoning_effort="low"`, "-c", f.grant(t, 2), "--json", "-"})
}

type compositionIdentity struct{ principal string }

func (r compositionIdentity) ResolveStageIdentity(_ context.Context, c executor.RunStateContext, _ string, _ executor.AffinitySession) (worker.StageIdentity, error) {
	principal := r.principal
	if principal == "same" {
		principal = c.AuthorRef
	}
	return worker.StageIdentity{Principal: principal, PortabilityScope: "trusted-isolated-scope"}, nil
}
func TestAdhocWorkflowIndependentIdentityPort(t *testing.T) {
	for _, principal := range []string{"same", "collision", "isolated-principal"} {
		t.Run(principal, func(t *testing.T) {
			wf := strings.Replace(threeStageExecutionWorkflow(), "engine: aux, model: pi-review:high", "engine: aux, model: pi-review:high, independent_of: alpha", 1)
			f := nativeComposition(t, wf)
			f.deps.Adhoc.StageIdentityResolver = compositionIdentity{principal}
			if principal == "collision" {
				if err := os.WriteFile(filepath.Join(f.capture, "collision"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := f.run(t)
			if principal == "collision" {
				assertSessionEscalation(t, out, err, "STAGE_IDENTITY_COLLISION")
				return
			}
			if principal == "same" {
				assertSessionEscalation(t, out, err, "STAGE_IDENTITY_UNAVAILABLE")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			state := f.record(t, out.RunID)
			if len(state.StageVisits) != 3 || state.StageVisits[1].Session.Principal != principal || state.AffinitySessions["alpha"].Principal == principal {
				t.Fatal(state)
			}
			if f.argv(t, "codex", 2)[2] != "author-session" {
				t.Fatal("independent principal replaced author session")
			}
		})
	}
}

func TestAdhocWorkflowRunStateReopenedBeforeGate(t *testing.T) {
	for _, boundary := range []struct {
		from, to string
		visits   int
	}{{"alpha", "beta", 1}, {"beta", "omega", 2}} {
		t.Run(boundary.from, func(t *testing.T) {
			// Reopen before the next resolver, and prove a final-only gate does not skip work.
			wf := executionTwoStates + fmt.Sprintf("gate_bindings:\n - {transition: {from: %s, to: %s}, gate: inspect, auto: true}\ngates: {inspect: {}}\n", boundary.from, boundary.to)
			f := nativeComposition(t, wf)
			reopened := false
			f.gates.after = func() {
				db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				var raw []byte
				if err = db.QueryRowContext(t.Context(), "SELECT state_json FROM run_states").Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var state executor.RunState
				if err = json.Unmarshal(raw, &state); err != nil {
					t.Fatal(err)
				}
				if len(state.StageVisits) != boundary.visits || state.StageVisits[boundary.visits-1].Status != "complete" || state.AffinitySessions["alpha"].SessionID != "author-session" {
					t.Fatalf("gate preceded durable stage output: %+v", state)
				}
				for _, visit := range state.StageVisits {
					sum := sha256.Sum256([]byte(visit.Output.Content))
					if visit.Output.Digest != hex.EncodeToString(sum[:]) {
						t.Fatal("retained output digest mismatch")
					}
				}
				reopened = true
			}
			if _, err := f.run(t); err != nil {
				t.Fatal(err)
			}
			if !reopened {
				t.Fatal("gate did not independently reopen source database")
			}

		})
	}
}

type rejectSessionSink struct {
	base     executor.EventSink
	rejected bool
	after    []string
}

func (s *rejectSessionSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	if s.rejected {
		s.after = append(s.after, event.Kind)
	}
	if event.Kind == "run_state_mutation" {
		var payload struct{ Mutation executor.RunStateMutation }
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return executor.EventReceipt{}, err
		}
		if payload.Mutation.Kind == "observe_session" {
			s.rejected = true
			return executor.EventReceipt{}, errors.New("session persistence unavailable")
		}
	}
	return s.base.Deliver(ctx, event)
}
func TestAdhocWorkflowSessionPersistenceFailureHolds(t *testing.T) {
	f := nativeComposition(t, executionTwoStates)
	var sink *rejectSessionSink
	f.deps.Adhoc.WrapSink = func(base executor.EventSink) executor.EventSink { sink = &rejectSessionSink{base: base}; return sink }
	out, err := f.run(t)
	var recovery *executor.RunStateRecoveryError
	if !errors.As(err, &recovery) || sink == nil || !sink.rejected {
		t.Fatalf("missing persistence recovery: %v", err)
	}
	if out.Observation == nil || out.Observation.Terminal.Confirmed {
		t.Fatal("uncertain session selected a terminal", out.Observation)
	}
	for _, kind := range sink.after {
		if kind != "recovery_hold" {
			t.Errorf("dependent effect after uncertain session: %s", kind)
		}
	}
	if _, e := os.Stat(filepath.Join(f.capture, "codex-2.argv")); !os.IsNotExist(e) {
		t.Fatal("dependent native invocation", e)
	}
	state := f.record(t, out.RunID)
	if len(state.StageVisits) != 1 || state.StageVisits[0].Status != "in_flight" || len(state.AffinitySessions) != 0 {
		t.Fatal(state)
	}
}

func TestAdhocWorkflowRunStateMissingAfterVisitEscalates(t *testing.T) {
	wf := executionTwoStates + "gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: inspect, auto: true}\ngates: {inspect: {}}\n"
	f := nativeComposition(t, wf)
	f.gates.after = func() {
		db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, err = db.ExecContext(t.Context(), "DELETE FROM run_states"); err != nil {
			t.Fatal(err)
		}
	}
	out, err := f.run(t)
	assertSessionEscalation(t, out, err, "SESSION_AFFINITY_MISSING")
	if _, err = os.Stat(filepath.Join(f.capture, "codex-2.argv")); !os.IsNotExist(err) {
		t.Fatal("missing record was replaced with a fresh session", err)
	}
}

func TestNativeCommitIdentitySurvivesRevision(t *testing.T) {
	wf := executionTwoStates + "gate_bindings:\n - {transition: {from: alpha, to: beta}, gate: code_review, auto: true}\ngates: {code_review: {}}\n"
	f := nativeComposition(t, wf)
	const identity = "First Team <first@example.invalid>"
	if err := config.WriteKey(f.root, config.CommitIdentityKey, identity); err != nil {
		t.Fatal(err)
	}
	f.gates.rejectFirst = true
	f.gates.after = func() {
		if err := config.WriteKey(f.root, config.CommitIdentityKey, "Later Team <later@example.invalid>"); err != nil {
			t.Error(err)
		}
	}
	for n := 1; n <= 3; n++ {
		effect := `printf '%s <%s>\n%s <%s>\n' "$GIT_AUTHOR_NAME" "$GIT_AUTHOR_EMAIL" "$GIT_COMMITTER_NAME" "$GIT_COMMITTER_EMAIL" >> "$WEFT_NATIVE_CAPTURE/idents"
`
		if err := os.WriteFile(filepath.Join(f.capture, fmt.Sprintf("effect-%d", n)), []byte(effect), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := execproc.WithProcessIdentityProbe(t.Context(), cacheFixtureProbe{})
	_, err := dispatch.NewService(f.deps).Dispatch(ctx, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Executor: "native"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.gates.calls != 2 || !strings.Contains(strings.Join(f.argv(t, "codex", 2), " "), "resume author-session") {
		t.Fatal("expected a revision resuming the first session")
	}
	data, err := os.ReadFile(filepath.Join(f.capture, "idents"))
	if err != nil || string(data) != strings.Repeat(identity+"\n", 6) {
		t.Fatalf("author and committer across three launches: %q, %v", data, err)
	}
}
