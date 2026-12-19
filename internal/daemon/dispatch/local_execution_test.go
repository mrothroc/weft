//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	hostprocess "wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/nativecapture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocLocalExecutionRetainsCleanBase(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	base := strings.Replace(adhocWorkflowFixture, "name: prepare,", "name: prepare, execution: {engine: writer},", 1)
	gitfixture.Init(t, root, gitfixture.InitOptions{Config: [][2]string{{"maintenance.auto", "false"}, {"gc.auto", "0"}}, Files: map[string]string{".gitignore": ".weft/*\n!.weft/process.yaml\n", ".weft/process.yaml": base, "result.txt": ""}})
	if err = os.WriteFile(filepath.Join(root, ".weft/project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	before := fixtureGit(t, root, "rev-parse", "HEAD")
	resolver, err := hostprocess.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, second := range []string{"writer", "reviewer"} {
		t.Run(second, func(t *testing.T) {
			if second == "reviewer" {
				if err := os.WriteFile(filepath.Join(root, ".weft/execution.local.yaml"), []byte("stages: {prepare: {options: {effort: high}}, finish: {engine: reviewer, model: special}}"), 0600); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, root, "check-ignore", ".weft/execution.local.yaml")
			}
			if got := fixtureGit(t, root, "status", "--porcelain"); got != "" {
				t.Fatal(got)
			}
			registry := iexecutor.NewExecutorRegistry()
			builtins.Register(registry, builtins.Options{Surface: builtins.SurfaceWorker, Verbosity: executor.VerbosityQuiet, LookPath: func(path string) (string, error) { return path, nil }})
			var configs []iexecutor.ExecutorConfig
			captures := map[string]string{}
			for _, name := range []string{"writer", "reviewer"} {
				bin, dir := nativecapture.NewNativeCaptureWithReadiness(t, `test ! -e .weft/execution.local.yaml
echo "fixture stage `+name+`" >> result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam fixture
printf '%s\n' '{"type":"thread.started","thread_id":"session-`+name+`"}' '{"type":"item.completed","item":{"type":"agent_message","text":"fixture stage"}}' '{"type":"turn.completed"}'
`, "login", "status")
				captures[name] = dir
				configs = append(configs, iexecutor.ExecutorConfig{Name: name, Adapter: "codex", BinaryPath: bin, Model: "baseline", MaxConcurrent: 1, EnvAllowlist: []string{"PATH", "TMPDIR"}})
			}
			if err := registry.LoadFromConfig(configs); err != nil {
				t.Fatal(err)
			}
			deps := dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Registry: registry, BootConfig: dispatch.ConfigSnapshot{ExecutorDefaults: registry.ExecutionDefaults()}, Adhoc: &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), ExecutionSettingsVersion: executor.ExecutionSettingsVersion, EngineFactory: runcomposition.EngineFactoryFromRegistry(registry), Capabilities: runcomposition.Capabilities{Gates: &contentGate{}, Prompts: worker.DefaultPromptContextExtractor()}}}
			input := adhocInput()
			input.Executor = "writer"
			input.Model = "baseline"
			out, err := dispatch.NewService(deps).Dispatch(execproc.WithProcessIdentityProbe(t.Context(), timeoutSnapshotDrainProbe{}), input)
			if err != nil || out.Result == nil {
				t.Fatalf("%v %+v", err, out)
			}
			state := (&chainFixture{root: root}).record(t, out.RunID)
			v := state.StageVisits
			r := out.Result
			t.Logf("run=%s ref=%s base=%s head=%s", out.RunID, r.RefName, r.BaseCommit, r.HeadCommit)
			for _, visit := range v {
				t.Logf("stage=%s engine=%s status=%s", visit.Stage, visit.SelectedEngine, visit.Status)
			}
			if len(v) != 2 || v[0].Stage != "prepare" || v[0].SelectedEngine != "writer" || v[1].Stage != "finish" || v[1].SelectedEngine != second || v[0].Status != "complete" || v[1].Status != "complete" {
				t.Fatal("wrong visits")
			}
			if second == "reviewer" && (!strings.Contains(strings.Join(nativecapture.NativeArgs(t, captures["writer"], 1), " "), "high") || !strings.Contains(strings.Join(nativecapture.NativeArgs(t, captures["reviewer"], 1), " "), "special")) {
				t.Fatal("wrong adapter settings")
			}
			if r.BaseCommit != before || fixtureGit(t, root, "rev-parse", r.RefName) != r.HeadCommit || fixtureGit(t, root, "rev-parse", r.RefName+"~2") != before || fixtureGit(t, root, "diff", "--name-only", before, r.RefName) != "result.txt" || fixtureGit(t, root, "rev-parse", "HEAD") != before || fixtureGit(t, root, "status", "--porcelain") != "" {
				t.Fatal("unexpected branch history or dirty checkout")
			}
		})
	}
}

type overridePoolEnqueuer struct{ *collaborators }

func (overridePoolEnqueuer) ValidateExecutionContract(_ context.Context, r dispatch.EnqueueRequest) error {
	return dispatch.ValidatePoolExecutionSupport(r, 1, 1, 1, 1)
}

func TestPoolLocalExecutionFreezesOverrides(t *testing.T) {
	def := frozenPoolWorkflow(t, "stages: {alpha: {options: {effort: high}}, beta: {engine: reviewer, model: special}}")
	if a := def.States["alpha"].Execution; a == nil || a.Options["effort"] != "high" {
		t.Fatal("lost frozen effort")
	}
}

func TestPoolLocalExecutionEngineAndModelOnly(t *testing.T) {
	def := frozenPoolWorkflow(t, "stages: {beta: {engine: reviewer, model: special}}")
	if def.States["alpha"].Execution != nil || len(def.States["beta"].Execution.Options) != 0 {
		t.Fatal("expected only engine and model on beta")
	}
}

func frozenPoolWorkflow(t *testing.T, local string) *process.ProcessDefinition {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	base := poolExecutionWorkflow("")
	for path, body := range map[string]string{"process.yaml": base, "execution.local.yaml": local} {
		if err := os.WriteFile(filepath.Join(root, ".weft", path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := &collaborators{}
	deps := dispatch.Deps{ProjectRoot: root, ProcessResolver: executionResolver(t, root, ""), Enqueuer: capablePoolEnqueuer{c}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}}
	input := dispatch.EnqueueInput{AdmissionKey: "pool-settings", Prompt: "fixture", ProjectID: "project", Executor: "engine", Workflow: "simple-pipeline"}
	cfg := dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{
		"engine": {Adapter: "codex", Model: "base"}, "reviewer": {Adapter: "codex", Model: "default"},
	}}
	if _, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, cfg); err == nil || !strings.Contains(err.Error(), executor.ExecutionContractUnsupported) || len(c.requests) > 0 {
		t.Fatalf("legacy provider must refuse before enqueue: %v", err)
	}
	deps.Enqueuer = overridePoolEnqueuer{c}
	p, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	if err = os.Remove(filepath.Join(root, ".weft", "execution.local.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(c.requests) != 1 {
		t.Fatalf("requests=%d", len(c.requests))
	}
	replay, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.FinalizeSession(t.Context())
	if _, err = replay.Submit(t.Context()); err != nil || len(c.requests) != 1 {
		t.Fatalf("replay resubmitted or refused: %v", err)
	}
	data, err := json.Marshal(c.requests[0])
	if err != nil {
		t.Fatal(err)
	}
	var req dispatch.EnqueueRequest
	if err = json.Unmarshal(data, &req); err != nil {
		t.Fatal(err)
	}
	if _, err = dispatch.LocalQueueSpecFromRequest(req); err != nil {
		t.Fatal(err)
	}
	if req.Contract.ExecutionSettingsVersion != 2 || req.Workflow.ProcessYAML != base {
		t.Fatal("lost source or settings version")
	}
	def, err := req.Workflow.EffectiveDefinition()
	if err != nil {
		t.Fatal(err)
	}
	b := def.States["beta"].Execution
	if b == nil || b.Engine != "reviewer" || b.Model != "special" {
		t.Fatal("lost frozen settings")
	}
	req.Workflow.StageOverrides = nil
	if err = dispatch.CheckPoolExecutionRequest(req); err == nil {
		t.Fatal("accepted stripped v2 request")
	}
	return def
}

func TestLocalExecutionRangeHandoff(t *testing.T) {
	f := newChainFixture(t)
	ctx := execproc.WithProcessIdentityProbe(t.Context(), timeoutSnapshotDrainProbe{})
	apply := func(effort string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.root, process.LocalExecutionPath), []byte("stages: {beta: {options: {effort: "+effort+"}}}"), 0600); err != nil {
			t.Fatal(err)
		}
		file, err := process.LoadProjectWorkflowFile(f.root)
		if err != nil {
			t.Fatal(err)
		}
		f.policy.fingerprint, err = daemonproto.WorkflowDefinitionFingerprint(file.Definition)
		if err != nil {
			t.Fatal(err)
		}
	}
	apply("low")
	if _, err := f.service(t).Dispatch(ctx, f.input("alpha", "checkpoint")); err != nil {
		t.Fatal(err)
	}
	apply("high")
	if _, err := f.service(t).Dispatch(ctx, f.input("checkpoint", "omega")); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatalf("changed overrides: %v", err)
	}
	apply("low")
	if _, err := f.service(t).Dispatch(ctx, f.input("checkpoint", "omega")); err != nil {
		t.Fatalf("matching overrides: %v", err)
	}
}
