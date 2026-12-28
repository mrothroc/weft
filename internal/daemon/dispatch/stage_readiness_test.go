//go:build unix

package dispatch_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	iexecutor "wefthq.dev/weft/internal/executor"
)

const singleReadinessStage = `process: {name: adhoc-fixture}
initial: prepare
states:
 - {name: prepare, executor_action: implement, execution: {engine: codex}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: prepare, to: [done]}
gate_bindings:
 - {transition: {from: prepare, to: done}, gate: fixture_content, auto: true}
gates: {fixture_content: {}}
`

type stageReadinessCase struct {
	workflow             string
	override             bool
	unavailable, refused string
	unknown              string
	codexCalls, pigCalls int
	wantRuns             []string
}

func TestAdhocReadinessProbesEffectiveStageEngines(t *testing.T) {
	t.Run("override", func(t *testing.T) {
		checkStageReadiness(t, stageReadinessCase{workflow: singleReadinessStage, override: true, unavailable: "codex", pigCalls: 1, wantRuns: []string{"pig"}})
	})
	t.Run("tracked", func(t *testing.T) {
		checkStageReadiness(t, stageReadinessCase{workflow: singleReadinessStage, unavailable: "codex", refused: "codex", codexCalls: 1})
	})
	t.Run("replacement unavailable", func(t *testing.T) {
		checkStageReadiness(t, stageReadinessCase{workflow: singleReadinessStage, override: true, unavailable: "pig", refused: "pig", pigCalls: 1})
	})
}

func TestAdhocReadinessProbesInheritedStageEngine(t *testing.T) {
	workflow := strings.Replace(adhoctest.Workflow, "name: prepare,", "name: prepare, execution: {engine: codex},", 1)
	t.Run("default unavailable", func(t *testing.T) {
		// The worker orders its preflight by state name, so finish is checked first.
		checkStageReadiness(t, stageReadinessCase{workflow: workflow, override: true, unavailable: "codex", refused: "codex", codexCalls: 1})
	})
	t.Run("inconclusive default still checks replacement", func(t *testing.T) {
		checkStageReadiness(t, stageReadinessCase{
			workflow: workflow, override: true, unknown: "codex", unavailable: "pig",
			refused: "pig", codexCalls: 1, pigCalls: 1,
		})
	})
	t.Run("both ready", func(t *testing.T) {
		checkStageReadiness(t, stageReadinessCase{workflow: workflow, override: true, codexCalls: 1, pigCalls: 1, wantRuns: []string{"pig", "codex"}})
	})
}

func checkStageReadiness(t *testing.T, tc stageReadinessCase) {
	t.Helper()
	root, codex, gates, a, deps := adhoctest.New(t, true)
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".weft/process.yaml", tc.workflow)
	write(".gitignore", ".weft/daemon.db*\n.weft/execution.local.yaml\n")
	adhoctest.Git(t, root, "commit", "-qam", "tracked stage settings")
	if tc.override {
		write(".weft/execution.local.yaml", "stages: {prepare: {engine: pig}}\n")
	}
	probes := map[string]*readinessAdapter{"codex": {state: iexecutor.ReadinessReady}, "pig": {state: iexecutor.ReadinessReady}}
	if tc.unavailable != "" {
		probes[tc.unavailable].state = iexecutor.ReadinessUnavailable
	}
	if tc.unknown != "" {
		probes[tc.unknown].state = iexecutor.ReadinessUnknown
	}
	deps.Registry = iexecutor.NewExecutorRegistry()
	deps.Registry.RegisterAdapter("fake", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return probes[cfg.Name], nil })
	if err := deps.Registry.LoadFromConfig([]iexecutor.ExecutorConfig{
		{Name: "codex", Adapter: "fake", MaxConcurrent: 1},
		{Name: "pig", Adapter: "fake", MaxConcurrent: 1},
	}); err != nil {
		t.Fatal(err)
	}
	deps.BootConfig.ExecutorDefaults = deps.Registry.ExecutionDefaults()
	a.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	engines := map[string]*adhoctest.Engine{"codex": codex, "pig": adhoctest.NewEngine(t)}
	a.EngineFactory = func(name string) (executor.RuntimeEngine, error) { return engines[name], nil }
	if tc.refused != "" {
		deps.MintRunID = func() string {
			t.Error("readiness refusal reached admission")
			return "unexpected-run"
		}
	}
	input := adhoctest.Input()
	input.Executor = "codex"
	before := adhoctest.Git(t, root, "worktree", "list", "--porcelain")
	ctx := execproc.WithProcessIdentityProbe(t.Context(), adhoctest.SnapshotDrainProbe{})
	out, err := dispatch.NewService(deps).Dispatch(ctx, input)
	if probes["codex"].calls != tc.codexCalls || probes["pig"].calls != tc.pigCalls {
		t.Errorf("probes codex=%d pig=%d, want codex=%d pig=%d", probes["codex"].calls, probes["pig"].calls, tc.codexCalls, tc.pigCalls)
	}
	if tc.refused != "" {
		var refusal *iexecutor.EngineAuthUnavailableError
		if !errors.As(err, &refusal) || refusal.Engine != tc.refused || refusal.ReasonCode() != iexecutor.EngineAuthUnavailable {
			t.Fatalf("want auth refusal for %s, got %v", tc.refused, err)
		}
		if kind, code := dispatch.ClassifyOutcome(out, err); kind != "refused" || code != 2 {
			t.Fatalf("outcome=%s code=%d", kind, code)
		}
		if out.RunID != "" || out.Observation != nil || adhoctest.AdmissionRowCount(t, root) != 0 || adhoctest.LeaseRefs(t, root) != "" ||
			adhoctest.Git(t, root, "worktree", "list", "--porcelain") != before || len(gates.Inputs()) != 0 {
			t.Fatal("run effects before refusal")
		}
	} else {
		if err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		if out.Result == nil || out.Observation == nil || !out.Observation.Terminal.Confirmed {
			t.Fatalf("incomplete run: %+v", out.Observation)
		}
		visits := adhoctest.ReadRunState(t, root, out.RunID).StageVisits
		if len(visits) != len(tc.wantRuns) {
			t.Fatalf("visits=%v", visits)
		}
		for i, name := range tc.wantRuns {
			if visits[i].Stage != []string{"prepare", "finish"}[i] || visits[i].SelectedEngine != name || visits[i].Status != "complete" {
				t.Fatalf("visit %d=%+v, want %s complete", i, visits[i], name)
			}
		}
	}
	wantCounts := make(map[string]int)
	for _, name := range tc.wantRuns {
		wantCounts[name]++
	}
	for name, engine := range engines {
		count := wantCounts[name]
		if len(engine.Roots()) != count {
			t.Errorf("%s executions=%d, want %d", name, len(engine.Roots()), count)
		}
	}
}
