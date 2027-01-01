//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

type modelCheckingEngine struct {
	models []string
}

func (e *modelCheckingEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.models = append(e.models, lease.Contract.Model)
	if lease.Contract.Model != "accepted" {
		return gate.StageOutput{}, errors.New("fixture rejected model")
	}
	return (dispatchParityEngine{}).Execute(ctx, lease, ws)
}

// The process tests check stored task admission. Exercise the same submit
// wrapper against an in-process engine so its model refusal reaches both callers.
func TestReconcileApplyModelWithoutExecutor(t *testing.T) {
	for _, model := range []string{"accepted", "rejected"} {
		t.Run(model, func(t *testing.T) {
			root, _, _, adhoc, deps := cliWorkflowFixture(t)
			clifixture.PrepareCommand(t, reconcileCmd)
			reg := iexecutor.NewExecutorRegistry()
			reg.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return iexecutor.NewMockExecutor(), nil })
			if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}, {Name: "other", Adapter: "fixture"}}); err != nil {
				t.Fatal(err)
			}
			deps.DispatchConfigSource = func() (dispatch.ConfigSnapshot, error) {
				return dispatch.ConfigSnapshot{DefaultExecutor: "fixture"}, nil
			}
			engine := new(modelCheckingEngine)
			adhoc.EngineFactory = func(name string) (executor.RuntimeEngine, error) {
				if name != "fixture" {
					return nil, errors.New("wrong engine")
				}
				return engine, nil
			}
			tool := mcp.NewDaemonToolWithDeps(reg, deps)
			setDispatchParityCLI(t, tool)
			if err := reconcileCmd.ParseFlags([]string{"--apply", "--model", model}); err != nil {
				t.Fatal(err)
			}
			submit, err := reconcileSubmitter(reconcileCmd, tool.ForegroundDispatchService(nil).Dispatch)
			if err != nil {
				t.Fatal(err)
			}
			in := dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Root: root, Prompt: "fixture work", Workflow: "cli-fixture"}}
			out, err := submit(t.Context(), in)
			check := func(err error) {
				t.Helper()
				if len(engine.models) == 0 || (model == "accepted" && err != nil) || (model == "rejected" && (err == nil || !strings.Contains(err.Error(), "fixture rejected model"))) {
					t.Fatalf("models=%v err=%v", engine.models, err)
				}
				for _, got := range engine.models {
					if got != model {
						t.Fatalf("got model %q, want %q", got, model)
					}
				}
				engine.models = nil
			}
			check(err)
			if out.EngineProvenance == nil || out.EngineProvenance.Executor != "fixture" || out.EngineProvenance.Model != model {
				t.Fatalf("provenance %+v", out.EngineProvenance)
			}
			tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--prompt", in.Prompt, "--workflow", in.Workflow, "--root", root, "--model", model})
			check(tasksDispatchCmd.Execute())
		})
	}
}
