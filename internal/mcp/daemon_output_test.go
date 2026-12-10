package mcp_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

const outputFixture = "executor output\nline two\n"

func TestDaemonOutput_WritesSecureUniqueTempFile(t *testing.T) {
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{
		StatusQuerier: &mockStatusQuerier{result: &mcp.TaskStatusResult{
			TaskID: "task-123",
			Status: "completed",
			Output: outputFixture,
		}},
	})

	first := callOutput(t, tool)
	second := callOutput(t, tool)

	if first.File == second.File {
		t.Fatalf("output file path reused: %s", first.File)
	}
	oldPath := filepath.Join(os.TempDir(), "weft-output-task-123.log")
	for _, resp := range []outputResponse{first, second} {
		if resp.File == oldPath {
			t.Fatalf("file path = %q, want unpredictable suffix", resp.File)
		}
		assertOutputFile(t, resp.File, outputFixture)
	}
}

type outputResponse struct {
	TaskID string `json:"task_id"`
	Status string `json:"status"`
	File   string `json:"file"`
	Size   int    `json:"size"`
	Hint   string `json:"hint"`
}

func callOutput(t *testing.T, tool *mcp.DaemonTool) outputResponse {
	t.Helper()
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "output",
		"task_id": "task-123",
	})
	if result.IsError {
		t.Fatalf("expected output success, got error: %s", daemonResultText(t, result))
	}

	var resp outputResponse
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.TaskID != "task-123" {
		t.Fatalf("task_id = %q, want task-123", resp.TaskID)
	}
	if resp.Status != "completed" {
		t.Fatalf("status = %q, want completed", resp.Status)
	}
	if resp.Size != len(outputFixture) {
		t.Fatalf("size = %d, want %d", resp.Size, len(outputFixture))
	}
	if resp.File == "" {
		t.Fatal("file path is empty")
	}
	t.Cleanup(func() {
		if err := os.Remove(resp.File); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove output file: %v", err)
		}
	})
	return resp
}

func assertOutputFile(t *testing.T, path string, want string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat output file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %#o, want 0600", got)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read output file: %v", err)
	}
	if string(content) != want {
		t.Fatalf("content = %q, want %q", content, want)
	}
}
