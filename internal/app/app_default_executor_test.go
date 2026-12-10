package app

import (
	"strings"
	"testing"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

func TestDefaultExecutorProjectionPool(t *testing.T) {
	root := t.TempDir()
	writeDaemonYAML(t, root, "executors: [{name: other, adapter: pi, max_concurrent: 1}]\nenabled_executors: [pi]\ndefault_executor: pi\n")
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", func(executor.ExecutorConfig) (executor.Executor, error) { return executor.NewMockExecutor(), nil })
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "other", Adapter: "fixture"}, {Name: "pi", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	queue := newReceiptCaptureEnqueuer(t, root, "other", "pi")
	tool := mcp.NewDaemonToolWithDeps(registry, mcp.DaemonToolDeps{
		ProjectRoot: root, LocalEnqueuer: queue, ProcessResolver: fixtureresolver.New(t),
		DispatchDeps:         &mcp.DispatchDeps{Hydrator: appStubHydrator{}},
		DispatchConfigSource: buildDispatchConfigSource(root),
	})
	request := gomcp.CallToolRequest{}
	request.Params.Arguments = map[string]any{"action": "enqueue", "task_id": "task-e2e-1", "force": true, "workflow": "simple-pipeline"}
	result, err := tool.Handle(t.Context(), request)
	if err != nil || result.IsError {
		t.Fatalf("enqueue = %+v, %v", result, err)
	}
	if queue.lastReq.RequiredEngine != "pi" {
		t.Fatalf("submitted engine = %q, want pi", queue.lastReq.RequiredEngine)
	}
}

func TestDefaultExecutorProjectionRefusesUnknown(t *testing.T) {
	root := t.TempDir()
	writeDaemonYAML(t, root, "enabled_executors: [pi]\ndefault_executor: missing\n")
	tool := mcp.NewDaemonToolWithDeps(executor.NewExecutorRegistry(), mcp.DaemonToolDeps{ProjectRoot: root, DispatchConfigSource: buildDispatchConfigSource(root)})
	_, err := tool.ForegroundDispatchService(nil).SnapshotConfig()
	if err == nil || !strings.Contains(err.Error(), `default_executor "missing" does not name a configured executor`) {
		t.Fatalf("live dispatch projection = %v", err)
	}
}
