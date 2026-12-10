package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/mcp"
)

func TestDaemonResult_VerbosityDefault_IncludesOutput(t *testing.T) {
	completedAt := time.Now()
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:      "task-v-default",
			Status:      "completed",
			Output:      "executor transcript here",
			CompletedAt: &completedAt,
		},
	}

	tool := newResultTool(sq, nil)
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-v-default",
		// no verbosity set = default
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if resp["output"] != "executor transcript here" {
		t.Errorf("default verbosity should include output, got: %v", resp["output"])
	}
}

func TestDaemonResult_VerbosityVerbose_IncludesOutput(t *testing.T) {
	completedAt := time.Now()
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:      "task-v-verbose",
			Status:      "completed",
			Output:      "executor transcript here",
			CompletedAt: &completedAt,
		},
	}

	tool := newResultTool(sq, nil)
	result := callDaemonTool(t, tool, map[string]any{
		"action":    "result",
		"task_id":   "task-v-verbose",
		"verbosity": "verbose",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if resp["output"] != "executor transcript here" {
		t.Errorf("verbose verbosity should include output, got: %v", resp["output"])
	}
}

func TestDaemonResult_VerbosityQuiet_OmitsOutput(t *testing.T) {
	completedAt := time.Now()
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:      "task-v-quiet",
			Status:      "completed",
			Output:      "executor transcript here",
			CompletedAt: &completedAt,
		},
	}

	tool := newResultTool(sq, nil)
	result := callDaemonTool(t, tool, map[string]any{
		"action":    "result",
		"task_id":   "task-v-quiet",
		"verbosity": "quiet",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Quiet mode should omit the output field entirely (omitempty in JSON).
	if output, ok := resp["output"]; ok && output != "" {
		t.Errorf("quiet verbosity should omit output, got: %v", output)
	}

	// Status should still be present.
	if resp["status"] != "completed" {
		t.Errorf("status should still be present, got: %v", resp["status"])
	}
}

func TestTaskSnapshot_VerbosityQuiet_OmitsOutput(t *testing.T) {
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID: "task-status-quiet",
			Status: "leased",
			Output: "some progress output",
		},
	}

	raw := readTaskStatusFixture(t, sq, "task-status-quiet", "quiet")

	text := raw
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Quiet mode should omit the output field.
	if output, ok := resp["output"]; ok && output != "" {
		t.Errorf("quiet verbosity should omit output in status, got: %v", output)
	}

	// Hint should still be present (it's not "output").
	if hint, ok := resp["hint"].(string); !ok || hint == "" {
		t.Error("hint should still be present for leased task")
	}
}

func TestTaskSnapshot_VerbosityDefault_IncludesOutput(t *testing.T) {
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID: "task-status-default",
			Status: "leased",
			Output: "some progress output",
		},
	}

	raw := readTaskStatusFixture(t, sq, "task-status-default", "default")

	text := raw
	if !strings.Contains(text, "some progress output") {
		t.Errorf("default verbosity should include output, got: %s", text)
	}
}
