//go:build unix

package dispatch_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/process"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// TestStockCodexWithoutModelRefusedOnBothPlacements: the stock workflow's
// engine stages run in native codex sessions, which need a resolved model
// (ADR 0022 section 4). With none from --model, the executor default or the
// stage, both placements refuse with the same typed reason before any effect.
func TestStockCodexWithoutModelRefusedOnBothPlacements(t *testing.T) {
	stock := sdlccontract.MustRead("software-engineering")
	modelless := dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex"}}}
	requireRefusal := func(t *testing.T, err error) {
		t.Helper()
		var required *executor.StageModelRequiredError
		if !errors.As(err, &required) || required.ReasonCode() != executor.StageModelRequired || required.State != "needs_design" || required.Engine != "fixture" || required.Adapter != "codex" {
			t.Fatalf("want STAGE_MODEL_REQUIRED at needs_design, got %v", err)
		}
	}
	requireNoAdmission := func(t *testing.T, root string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
			t.Fatalf("refused request created admission state: %v", err)
		}
	}
	t.Run("pool", func(t *testing.T) {
		for _, model := range []string{"", "fixture-model"} {
			root := t.TempDir()
			resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"software-engineering": stock}))
			if err != nil {
				t.Fatal(err)
			}
			c := &collaborators{}
			s := dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Enqueuer: capablePoolEnqueuer{c}, WorkSessionBeginner: c, TaskCreator: poolExecutionTaskCreator{c}})
			prepared, err := s.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "fixture", Model: model, Workflow: "software-engineering"}, modelless)
			if model != "" {
				if err != nil {
					t.Fatalf("pool refused a resolved model: %v", err)
				}
				prepared.FinalizeSession(t.Context())
				continue
			}
			requireRefusal(t, err)
			if prepared != nil || len(c.effects) != 0 || len(c.requests) != 0 {
				t.Fatalf("effects before refusal: %v %v", c.effects, c.requests)
			}
			requireNoAdmission(t, root)
		}
	})
	// Redispatch already requires --model, so its refusal comes from a stage
	// engine without one: the reviewer stage names its own engine here.
	t.Run("pool redispatch", func(t *testing.T) {
		reviewed := strings.Replace(string(stock), "execution: {independent_of: needs_design,", "execution: {engine: reviewer, independent_of: needs_design,", 1)
		named := strings.Replace(reviewed, "name: software-engineering", "name: simple-pipeline", 1)
		if named == string(stock) || !strings.Contains(named, "engine: reviewer") {
			t.Fatal("stock reviewer stage moved; update the fixture")
		}
		for _, reviewerModel := range []string{"", "reviewer-model"} {
			deps, probe := newRedispatchFixture(t)
			resolver, err := process.NewProcessResolver(t.Context(), deps.ProjectRoot, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": []byte(named)}))
			if err != nil {
				t.Fatal(err)
			}
			deps.ProcessResolver, deps.Enqueuer = resolver, capableRedispatchEnqueuer{probe}
			cfg := dispatch.ConfigSnapshot{ExecutorDefaults: executor.ExecutionSettingsSnapshot{"engine": {Adapter: "codex"}, "reviewer": {Adapter: "pi", Model: reviewerModel}}}
			prepared, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: probe.taskID, Model: "fixture-model", Executor: "engine"}, cfg)
			if reviewerModel != "" {
				if err != nil {
					t.Fatalf("redispatch refused resolved stage models: %v", err)
				}
				prepared.FinalizeSession(t.Context())
				continue
			}
			var required *executor.StageModelRequiredError
			if !errors.As(err, &required) || required.State != "design_ready" || required.Engine != "reviewer" || required.Adapter != "pi" {
				t.Fatalf("want STAGE_MODEL_REQUIRED at design_ready, got %v", err)
			}
			// Only the task, escalation and workflow-name reads precede it:
			// no reopen, session or submission.
			for _, effect := range probe.effects {
				if effect != "get" && effect != "pending" && effect != "workflow" {
					t.Fatalf("effect %q before refusal: %v", effect, probe.effects)
				}
			}
		}
	})
	t.Run("adhoc", func(t *testing.T) {
		for _, model := range []string{"", "fixture-model"} {
			root, engine, gates, authority, deps := adhoctest.New(t, false)
			authority.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
			resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"software-engineering": stock}))
			if err != nil {
				t.Fatal(err)
			}
			deps.ProcessResolver = resolver
			input := adhoctest.Input()
			input.Model, input.Workflow = model, "software-engineering"
			prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, modelless)
			if model != "" {
				if err != nil {
					t.Fatalf("ad hoc refused a resolved model: %v", err)
				}
				prepared.FinalizeSession(t.Context())
				continue
			}
			requireRefusal(t, err)
			if prepared != nil || len(engine.Roots()) != 0 || len(gates.Inputs()) != 0 {
				t.Fatalf("effects before refusal: roots=%v gates=%v", engine.Roots(), gates.Inputs())
			}
			requireNoAdmission(t, root)
		}
	})
}

type capableRedispatchEnqueuer struct{ *redispatchProbe }

func (capableRedispatchEnqueuer) ValidateExecutionContract(_ context.Context, r dispatch.EnqueueRequest) error {
	return dispatch.ValidatePoolExecutionSupport(r, 1, 1, 1)
}

func TestStageModelDefaultExecutorRefusedOnBothPlacements(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			root, engine, gates, authority, deps := adhoctest.New(t, false)
			authority.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
			if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft", "daemon.yaml"), []byte("enabled_executors: [pi]\ndefault_executor: pi\n"), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := daemon.LoadConfig(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			snapshot := dispatch.ConfigSnapshot{DefaultExecutor: cfg.DefaultExecutor, ExecutorDefaults: cfg.ExecutionDefaults()}
			c := &collaborators{}
			deps.Registry = preflightRegistry(t, []string{"sole", "pi"}, "pi")
			deps.ProcessResolver = executionResolver(t, root, "{session_affinity: beta}")
			deps.LocalEnqueuer = capablePoolEnqueuer{c}
			deps.TaskCreator, deps.WorkSessionBeginner = poolExecutionTaskCreator{c}, c
			input := dispatch.DispatchInput{Placement: placement, EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Workflow: "simple-pipeline"}}
			prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, snapshot)
			if prepared != nil {
				defer prepared.FinalizeSession(t.Context())
			}
			var required *executor.StageModelRequiredError
			if !errors.As(err, &required) || required.ReasonCode() != executor.StageModelRequired || required.Engine != "pi" || required.Adapter != "pi" || required.State != "alpha" {
				t.Fatalf("want STAGE_MODEL_REQUIRED for inherited pi without a model, got %v", err)
			}
			if prepared != nil || len(c.effects) != 0 || len(c.requests) != 0 || len(engine.Roots()) != 0 || len(gates.Inputs()) != 0 {
				t.Fatalf("effects before refusal: pool=%v requests=%v roots=%v gates=%v", c.effects, c.requests, engine.Roots(), gates.Inputs())
			}
			if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
				t.Fatalf("refusal created admission state: %v", err)
			}
		})
	}
}
