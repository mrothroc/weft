package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestEnqueueReportsInvalidProjectWorkflow pins that a broken
// .weft/process.yaml is reported as that file's parse error, with its path and
// line, before any admission effect, and that only true absence keeps the
// "Supply --workflow" remedy.
func TestEnqueueReportsInvalidProjectWorkflow(t *testing.T) {
	const remedy = "Supply --workflow <name> or configure the task project's process_name or active project workflow file, then dispatch again."
	cases := []struct {
		name, body, problem string
		line                int
	}{
		{name: "duplicate_key", body: "process: {name: a}\ninitial: x\ninitial: y\n", line: 3, problem: `mapping key "initial" already defined at line 2`},
		{name: "malformed", body: "process:\n  name: a\n states: x\n", line: 2, problem: "did not find expected key"},
		{name: "absent_control"},
	}
	for _, placement := range []string{"pool", "adhoc"} {
		for _, withResolver := range []bool{false, true} {
			for _, tc := range cases {
				t.Run(fmt.Sprintf("%s/resolver=%t/%s", placement, withResolver, tc.name), func(t *testing.T) {
					root := t.TempDir()
					var resolver *process.ProcessResolver
					if withResolver {
						var err error
						if resolver, err = process.NewProcessResolver(t.Context(), root, nil); err != nil {
							t.Fatal(err)
						}
					}
					path := filepath.Join(root, ".weft", "process.yaml")
					if tc.body != "" {
						if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
							t.Fatal(err)
						}
					}
					registry := iexecutor.NewExecutorRegistry()
					registry.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return iexecutor.NewMockExecutor(), nil })
					if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
						t.Fatal(err)
					}
					enqueuer := &captureEnqueuer{}
					tool := NewDaemonToolWithDeps(registry, DaemonToolDeps{
						ProjectRoot: root, Enqueuer: enqueuer, ProcessResolver: resolver,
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
							t.Error("workflow refusal reached engine construction")
							return nil, nil
						},
					}
					handler := composeToolHandlerDecorators(tool, nil, nil, nil, nil)
					var req gomcp.CallToolRequest
					req.Params.Arguments = map[string]any{"action": "enqueue", "task_id": "task", "placement": placement, "executor": "fixture", "force": true}
					out, err := handler(t.Context(), req)
					if err != nil || out == nil || !out.IsError || len(out.Content) == 0 {
						t.Fatalf("want MCP refusal, got %+v err=%v", out, err)
					}
					if enqueuer.got != nil {
						t.Fatalf("refusal enqueued %+v", enqueuer.got)
					}
					text, ok := out.Content[0].(gomcp.TextContent)
					if !ok {
						t.Fatalf("want text content, got %+v", out.Content[0])
					}
					var envelope struct {
						Code    string         `json:"code"`
						Message string         `json:"message"`
						Details map[string]any `json:"details"`
					}
					if err := json.Unmarshal([]byte(text.Text), &envelope); err != nil {
						t.Fatalf("decode %q: %v", text.Text, err)
					}
					if tc.body == "" {
						if envelope.Code != "INVALID_PARAMS" || envelope.Message != remedy || envelope.Details["error_kind"] != "dispatch_workflow_required" {
							t.Fatalf("absent workflow lost its remedy: %s", text.Text)
						}
						return
					}
					want := fmt.Sprintf("Fix the project workflow file %s at line %d: %s. Then dispatch again.", path, tc.line, tc.problem)
					if envelope.Code != "INVALID_PARAMS" || envelope.Message != want {
						t.Fatalf("want INVALID_PARAMS %q, got %s", want, text.Text)
					}
					if envelope.Details["error_kind"] != "dispatch_project_workflow_invalid" || envelope.Details["path"] != path || envelope.Details["line"] != float64(tc.line) {
						t.Fatalf("details do not name the file: %s", text.Text)
					}
					if placement == "adhoc" && (envelope.Details["cause"] == nil || envelope.Details["next_step"] == nil) {
						t.Fatalf("ad hoc refusal lacks its guidance: %s", text.Text)
					}
				})
			}
		}
	}
}
