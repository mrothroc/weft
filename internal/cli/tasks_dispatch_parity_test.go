package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
)

const parityPoolWorkflow = `process: {name: dispatch-fixture}
initial: first
states:
 - {name: first, executor_action: implement}
 - {name: work, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [work]}
 - {from: work, to: [done]}
`

type parityStartState struct{}

func (parityStartState) ResolveWorkflowStartState(context.Context, mcp.WorkflowStartStateRequest) (mcp.WorkflowStartStateAnswer, error) {
	return mcp.WorkflowStartStateAnswer{StartState: "work", Source: daemonproto.WorkflowStartSourceStatusMatch, ProcessName: "dispatch-fixture"}, nil
}

type parityQueueRow struct {
	TaskID   string
	Engine   string                 `json:"required_engine"`
	Workflow *executor.WorkflowSpec `json:"workflow"`
}

func readParityQueueRow(t *testing.T, queue *fifoQueue) parityQueueRow {
	t.Helper()
	db, err := sql.Open("sqlite", queue.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close parity queue database: %v", err)
		}
	})
	var row parityQueueRow
	var status string
	var raw []byte
	if err := db.QueryRowContext(t.Context(), "SELECT task_id, status, task_spec FROM task_queue").Scan(&row.TaskID, &status, &raw); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue").Scan(&count); err != nil || count != 1 || status != "pending" {
		t.Fatalf("want one pending row, got count=%d status=%q err=%v", count, status, err)
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestDispatchPoolQueueParity(t *testing.T) {
	const task = "fixture-task"
	for _, surface := range []string{"cli_default", "cli_explicit", "mcp_explicit"} {
		t.Run(surface, func(t *testing.T) {
			out := singleShotCommandFixture(t)
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(parityPoolWorkflow), 0600); err != nil {
				t.Fatal(err)
			}
			resolver, err := process.NewProcessResolver(t.Context(), root, nil)
			if err != nil {
				t.Fatal(err)
			}
			reg := iexecutor.NewExecutorRegistry()
			reg.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
				return iexecutor.NewMockExecutor(), nil
			})
			if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
				t.Fatal(err)
			}
			queue := newDispatchProviderQueue(t, root, task)
			tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
				ProjectRoot: root, LocalEnqueuer: mcp.NewLocalEnqueuer(reg, queue),
				DispatchDeps:    &mcp.DispatchDeps{Hydrator: dispatchTestHydrator{}},
				ProcessResolver: resolver, WorkflowStartStateResolver: parityStartState{},
				DispatchConfigSource: func() (dispatch.ConfigSnapshot, error) {
					return dispatch.ConfigSnapshot{DefaultExecutor: "fixture"}, nil
				},
			})
			switch surface {
			case "mcp_explicit":
				dispatchParityMCP(t, tool, map[string]any{"action": "enqueue", "task_id": task, "placement": "pool"})
			default:
				setDispatchParityCLI(t, tool)
				args := []string{task}
				if surface == "cli_explicit" {
					args = append(args, "--placement", "pool")
				}
				tasksDispatchCmd.SetArgs(args)
				if err := tasksDispatchCmd.Execute(); err != nil {
					t.Fatalf("CLI pool dispatch: %v\n%s", err, out)
				}
			}
			row := readParityQueueRow(t, queue)
			if row.TaskID != task || row.Engine != "fixture" || row.Workflow == nil ||
				row.Workflow.ProcessName != "dispatch-fixture" || row.Workflow.ProcessYAML != parityPoolWorkflow || row.Workflow.StartState != "work" {
				t.Fatalf("persisted dispatch = %+v workflow=%+v", row, row.Workflow)
			}
			t.Logf("persisted task=%s engine=%s workflow=%s start=%s", row.TaskID, row.Engine, row.Workflow.ProcessName, row.Workflow.StartState)
		})
	}
}

func setDispatchParityCLI(t *testing.T, tool *mcp.DaemonTool) {
	t.Helper()
	previous := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
	t.Cleanup(func() { tasksDispatchInvokerFactory = previous })
}

func dispatchParityMCP(t *testing.T, tool *mcp.DaemonTool, args map[string]any) string {
	t.Helper()
	var req gomcp.CallToolRequest
	req.Params.Name = "daemon"
	req.Params.Arguments = args
	result, err := tool.Handle(t.Context(), req)
	if err != nil || result == nil || len(result.Content) == 0 {
		t.Fatalf("MCP dispatch: %+v, %v", result, err)
	}
	message, ok := result.Content[0].(gomcp.TextContent)
	if !ok || result.IsError {
		t.Fatalf("MCP dispatch: %+v", result.Content)
	}
	return message.Text
}
