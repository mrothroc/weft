package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

func TestHandleEnqueue_WithPrompt(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	enqueuer := &mockEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		LocalEnqueuer: enqueuer,
	})

	t.Run("prompt_enqueue_succeeds", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action":     "enqueue",
			"prompt":     "run all unit tests and report failures",
			"project_id": "test-project",
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}

		text := daemonResultText(t, result)
		var parsed struct {
			TaskID string `json:"task_id"`
			Status string `json:"status"`
			Queue  string `json:"queue"`
		}
		if err := json.Unmarshal([]byte(text), &parsed); err != nil {
			t.Fatalf("unmarshal: %v\ntext: %s", err, text)
		}

		if parsed.Status != "enqueued" {
			t.Errorf("Status = %q, want %q", parsed.Status, "enqueued")
		}
		if parsed.TaskID == "" {
			t.Error("TaskID should not be empty")
		}

		// Verify the enqueuer received a spec containing the prompt.
		if !strings.Contains(string(enqueuer.lastReq.TaskSpec), "run all unit tests") {
			t.Error("task spec should contain the prompt text")
		}
	})

	t.Run("neither_task_id_nor_prompt_errors", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action": "enqueue",
		})

		if !result.IsError {
			t.Fatal("expected error when neither task_id nor prompt provided")
		}
		text := daemonResultText(t, result)
		if !strings.Contains(text, "task_id or prompt is required") {
			t.Errorf("error = %q, want mention of 'task_id or prompt'", text)
		}
	})

	t.Run("prompt_with_root_enqueue", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action":     "enqueue",
			"prompt":     "check the logs",
			"root":       "/var/log",
			"project_id": "test-project",
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}

		// Verify root is in the spec.
		if !strings.Contains(string(enqueuer.lastReq.TaskSpec), "/var/log") {
			t.Error("task spec should contain the root path")
		}
	})
}
