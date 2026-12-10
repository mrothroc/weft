package mcp

import (
	"context"
	"encoding/json"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestDaemonEnqueueWorkflowRequiredEnvelope(t *testing.T) {
	const poolWant = `{"code":"INVALID_PARAMS","message":"Supply --workflow \u003cname\u003e or configure the task project's process_name or active project workflow file, then dispatch again.","details":{"error_kind":"dispatch_workflow_required"}}`
	// Ad hoc refusals also carry the operator cause and next step from the
	// dispatch guidance catalog; the pool envelope is unchanged.
	const adhocWant = `{"code":"INVALID_PARAMS","message":"Supply --workflow \u003cname\u003e or configure the task project's process_name or active project workflow file, then dispatch again.","details":{"cause":"The stored task has no resolved workflow.","error_kind":"dispatch_workflow_required","next_step":"Supply --workflow \u003cname\u003e or configure the task project's process_name or active project workflow file, then dispatch again."}}`
	for _, placement := range []string{"pool", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			registry := iexecutor.NewExecutorRegistry()
			registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return iexecutor.NewMockExecutor(), nil })
			if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
				t.Fatal(err)
			}
			tool := NewDaemonToolWithDeps(registry, DaemonToolDeps{
				ProjectRoot: t.TempDir(), Enqueuer: &captureEnqueuer{},
				DispatchDeps:       &DispatchDeps{Hydrator: stubDispatchHydrator{}, Lifecycle: stubDispatchLifecycle{}},
				PrerequisitePolicy: allowDispatchPrerequisitePolicy,
			})
			tool.dispatch.adhoc = &dispatch.AdhocDeps{
				RuntimeInputs: runtimepath.Capture(),
				Capabilities:  unusedWorkflowCapabilities{},
				TaskOwner:     "fixture",
				TaskCall: func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
					t.Error("workflow refusal reached ad hoc task coordination")
					return nil, nil
				},
				EngineFactory: func(string) (executor.RuntimeEngine, error) {
					t.Fatal("workflow refusal reached engine construction")
					return nil, nil
				},
			}
			handler := composeToolHandlerDecorators(tool, nil, nil, nil, nil)
			var req gomcp.CallToolRequest
			req.Params.Arguments = map[string]any{"action": "enqueue", "task_id": "task", "placement": placement, "executor": "fixture", "force": true}
			out, err := handler(t.Context(), req)
			if err != nil || out == nil || !out.IsError || len(out.Content) != 2 {
				t.Fatalf("want MCP workflow refusal, got %+v err=%v", out, err)
			}
			text, ok := out.Content[0].(gomcp.TextContent)
			want := poolWant
			if placement == "adhoc" {
				want = adhocWant
			}
			if !ok || text.Text != want {
				t.Fatalf("want %s, got %+v", want, out.Content[0])
			}
		})
	}
}

type unusedWorkflowGates struct{}

func (unusedWorkflowGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	panic("workflow refusal ran a gate")
}

type unusedWorkflowCapabilities struct{}

func (unusedWorkflowCapabilities) GateRunner() executor.GateRunnerIface { return unusedWorkflowGates{} }
func (unusedWorkflowCapabilities) PromptExtractor() worker.PromptContextExtractor {
	return worker.DefaultPromptContextExtractor()
}
func (unusedWorkflowCapabilities) Workflow(executor.TaskSource, worker.EngineFactory, executor.Provisioner) *worker.WorkflowRunner {
	panic("workflow refusal constructed the runner")
}
