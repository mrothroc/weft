//go:build unix

package adhoctest

import (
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
	base := strings.Replace(Workflow, "name: prepare,", "name: prepare, execution: {engine: writer},", 1)
	gitfixture.Init(t, root, gitfixture.InitOptions{Config: [][2]string{{"maintenance.auto", "false"}, {"gc.auto", "0"}}, Files: map[string]string{".gitignore": ".weft/*\n!.weft/process.yaml\n", ".weft/process.yaml": base, "result.txt": ""}})
	if err = os.WriteFile(filepath.Join(root, ".weft/project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	before := Git(t, root, "rev-parse", "HEAD")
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
				Git(t, root, "check-ignore", ".weft/execution.local.yaml")
			}
			if got := Git(t, root, "status", "--porcelain"); got != "" {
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
			deps := dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Registry: registry, BootConfig: dispatch.ConfigSnapshot{ExecutorDefaults: registry.ExecutionDefaults()}, Adhoc: &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), ExecutionSettingsVersion: executor.ExecutionSettingsVersion, EngineFactory: runcomposition.EngineFactoryFromRegistry(registry), Capabilities: runcomposition.Capabilities{Gates: &ContentGate{}, Prompts: worker.DefaultPromptContextExtractor()}}}
			input := Input()
			input.Executor = "writer"
			input.Model = "baseline"
			out, err := dispatch.NewService(deps).Dispatch(execproc.WithProcessIdentityProbe(t.Context(), SnapshotDrainProbe{}), input)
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
			if r.BaseCommit != before || Git(t, root, "rev-parse", r.RefName) != r.HeadCommit || Git(t, root, "rev-parse", r.RefName+"~2") != before || Git(t, root, "diff", "--name-only", before, r.RefName) != "result.txt" || Git(t, root, "rev-parse", "HEAD") != before || Git(t, root, "status", "--porcelain") != "" {
				t.Fatal("unexpected branch history or dirty checkout")
			}
		})
	}
}

func TestLocalExecutionRangeHandoff(t *testing.T) {
	f := newChainFixture(t)
	ctx := execproc.WithProcessIdentityProbe(t.Context(), SnapshotDrainProbe{})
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
