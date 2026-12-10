package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	coreexec "wefthq.dev/weft/core/executor"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// mockStatusQuerier implements mcp.TaskStatusQuerier for testing.
type mockStatusQuerier struct {
	result *mcp.TaskStatusResult
	err    error
}

func (m *mockStatusQuerier) GetTaskStatus(_ context.Context, _ string) (*mcp.TaskStatusResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.result, nil
}

// mockPatchDownloader implements mcp.PatchDownloader for testing.
type mockPatchDownloader struct {
	result *mcp.PatchDownloadResult
	err    error
}

func (m *mockPatchDownloader) Download(_ context.Context, _ string) (*mcp.PatchDownloadResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.result, nil
}

func newResultTool(sq mcp.TaskStatusQuerier, pd mcp.PatchDownloader) *mcp.DaemonTool {
	// result action is in the nil-registry allowlist, so nil registry is fine.
	return mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{
		StatusQuerier:   sq,
		PatchDownloader: pd,
	})
}

func TestDaemonResult_CompletedWithPatch(t *testing.T) {
	completedAt := time.Now()
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:      "task-123",
			Status:      "completed",
			Output:      "task completed successfully",
			CompletedAt: &completedAt,
		},
	}
	pd := &mockPatchDownloader{
		result: &mcp.PatchDownloadResult{
			PatchContent: []byte("diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n"),
			StatSummary:  " main.go | 2 +-\n 1 file changed, 1 insertion(+), 1 deletion(-)",
			ObjectPath:   "tenant-1/task-123/1/result.patch",
		},
	}

	tool := newResultTool(sq, pd)
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-123",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	if resp["task_id"] != "task-123" {
		t.Errorf("task_id = %v, want task-123", resp["task_id"])
	}
	if resp["status"] != "completed" {
		t.Errorf("status = %v, want completed", resp["status"])
	}
	if resp["output"] != "task completed successfully" {
		t.Errorf("output = %v, want 'task completed successfully'", resp["output"])
	}

	patchContent, ok := resp["patch_content"].(string)
	if !ok || patchContent == "" {
		t.Fatal("expected non-empty patch_content")
	}
	if !strings.Contains(patchContent, "diff --git") {
		t.Errorf("patch_content should contain diff header, got: %s", patchContent[:50])
	}

	patchStat, ok := resp["patch_stat"].(string)
	if !ok || patchStat == "" {
		t.Fatal("expected non-empty patch_stat")
	}
	if !strings.Contains(patchStat, "main.go") {
		t.Errorf("patch_stat should mention changed file, got: %s", patchStat)
	}

	patchSize, ok := resp["patch_size"].(float64)
	if !ok || patchSize == 0 {
		t.Errorf("expected non-zero patch_size, got %v", resp["patch_size"])
	}

	patchObject, ok := resp["patch_object"].(string)
	if !ok || patchObject == "" {
		t.Fatal("expected non-empty patch_object")
	}
	if !strings.Contains(patchObject, "result.patch") {
		t.Errorf("patch_object should contain result.patch, got: %s", patchObject)
	}

	if resp["patch_available"] != true {
		t.Errorf("patch_available = %v, want true", resp["patch_available"])
	}
	if resp["patch_uri"] != "tenant-1/task-123/1/result.patch" {
		t.Errorf("patch_uri = %v, want patch object path", resp["patch_uri"])
	}
	if resp["diff_stats"] != patchStat {
		t.Errorf("diff_stats = %v, want %q", resp["diff_stats"], patchStat)
	}
	hint, ok := resp["hint"].(string)
	if !ok || !strings.Contains(hint, "daemon action=apply task_id=task-123") {
		t.Errorf("hint should explain how to apply patch, got: %v", resp["hint"])
	}
}

func TestDaemonResult_CompletedNoPatch(t *testing.T) {
	completedAt := time.Now()
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:      "task-no-changes",
			Status:      "completed",
			Output:      "done",
			CompletedAt: &completedAt,
		},
	}
	// Download returns nil result = no patch
	pd := &mockPatchDownloader{result: nil}

	tool := newResultTool(sq, pd)
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-no-changes",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	if resp["status"] != "completed" {
		t.Errorf("status = %v, want completed", resp["status"])
	}

	msg, ok := resp["message"].(string)
	if !ok || msg == "" {
		t.Fatal("expected informative message for no-patch case")
	}
	if !strings.Contains(msg, "no file changes") && !strings.Contains(msg, "no patch") {
		t.Errorf("message should indicate no changes, got: %s", msg)
	}

	// Should not have patch fields
	if resp["patch_content"] != nil && resp["patch_content"] != "" {
		t.Errorf("expected empty patch_content for no-patch case, got: %v", resp["patch_content"])
	}
}

func TestDaemonResult_FailedWithPartialPatch(t *testing.T) {
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID: "task-failed",
			Status: "failed",
			Reason: "execution timeout",
		},
	}
	pd := &mockPatchDownloader{
		result: &mcp.PatchDownloadResult{
			PatchContent: []byte("diff --git a/partial.go b/partial.go\n"),
			StatSummary:  " partial.go | 0",
			ObjectPath:   "tenant-1/task-failed/1/result.patch",
		},
	}

	tool := newResultTool(sq, pd)
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-failed",
	})

	if result.IsError {
		t.Fatalf("expected success (failed tasks with patches are still retrievable), got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	if resp["status"] != "failed" {
		t.Errorf("status = %v, want failed", resp["status"])
	}
	if resp["reason"] != "execution timeout" {
		t.Errorf("reason = %v, want 'execution timeout'", resp["reason"])
	}

	patchContent, ok := resp["patch_content"].(string)
	if !ok || patchContent == "" {
		t.Fatal("expected partial patch to be returned even for failed tasks")
	}
	if !strings.Contains(patchContent, "partial.go") {
		t.Errorf("patch_content should contain partial changes, got: %s", patchContent)
	}
}

func TestDaemonResult_LeasedTaskReturnsPartialOutput(t *testing.T) {
	pct := 42
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:             "task-running",
			Status:             "leased",
			Output:             "partial transcript",
			ProgressPercentage: &pct,
			ProgressMessage:    "running tests",
		},
	}

	tool := newResultTool(sq, nil)
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-running",
	})

	if result.IsError {
		t.Fatalf("expected leased task result to succeed, got error: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, `"status":"leased"`) {
		t.Errorf("result should include leased status, got: %s", text)
	}
	if !strings.Contains(text, "partial transcript") {
		t.Errorf("result should include partial output, got: %s", text)
	}
	if !strings.Contains(text, "task still running") {
		t.Errorf("result should explain that output is partial, got: %s", text)
	}
}

func TestDaemonResult_NoPatchDownloader(t *testing.T) {
	completedAt := time.Now()
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:      "task-no-dl",
			Status:      "completed",
			Output:      "done",
			CompletedAt: &completedAt,
		},
	}

	// No patch downloader configured
	tool := newResultTool(sq, nil)
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-no-dl",
	})

	if result.IsError {
		t.Fatalf("expected success (graceful fallback), got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	if resp["status"] != "completed" {
		t.Errorf("status = %v, want completed", resp["status"])
	}
	if resp["output"] != "done" {
		t.Errorf("output = %v, want 'done'", resp["output"])
	}
	if resp["patch_available"] != false {
		t.Errorf("patch_available = %v, want false", resp["patch_available"])
	}

	// In local mode, message may be absent (output returned directly from queue).
	// In cloud mode without patch downloader, message indicates unavailable.
	if msg, ok := resp["message"].(string); ok && msg != "" {
		if !strings.Contains(msg, "unavailable") && !strings.Contains(msg, "local") {
			t.Errorf("unexpected message: %s", msg)
		}
	}
}

func TestDaemonResult_UsesStatusPatchMetadata(t *testing.T) {
	completedAt := time.Now()
	available := true
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:         "task-status-patch",
			Status:         "completed",
			Output:         "done",
			CompletedAt:    &completedAt,
			PatchAvailable: &available,
			PatchURI:       "gs://bucket/task-status-patch/result.patch",
			DiffStats:      " main.go | 2 +-",
		},
	}

	tool := newResultTool(sq, nil)
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-status-patch",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	var resp map[string]any
	text := daemonResultText(t, result)
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	if resp["patch_available"] != true {
		t.Errorf("patch_available = %v, want true", resp["patch_available"])
	}
	if resp["patch_uri"] != "gs://bucket/task-status-patch/result.patch" {
		t.Errorf("patch_uri = %v", resp["patch_uri"])
	}
	if resp["diff_stats"] != " main.go | 2 +-" {
		t.Errorf("diff_stats = %v", resp["diff_stats"])
	}
	if hint, ok := resp["hint"].(string); !ok || !strings.Contains(hint, "daemon action=apply task_id=task-status-patch") {
		t.Errorf("hint should explain how to apply patch, got: %v", resp["hint"])
	}
}

func TestTaskSnapshotIncludesPatchAvailability(t *testing.T) {
	available := true
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:         "task-status",
			Status:         "completed",
			PatchAvailable: &available,
			PatchURI:       "gs://bucket/task-status/result.patch",
			DiffStats:      " main.go | 2 +-",
		},
	}
	raw := readTaskStatusFixture(t, sq, "task-status", "default")

	var resp map[string]any
	text := raw
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	if resp["patch_available"] != true {
		t.Errorf("patch_available = %v, want true", resp["patch_available"])
	}
	if resp["patch_uri"] != "gs://bucket/task-status/result.patch" {
		t.Errorf("patch_uri = %v", resp["patch_uri"])
	}
	if resp["diff_stats"] != " main.go | 2 +-" {
		t.Errorf("diff_stats = %v", resp["diff_stats"])
	}
}

func TestTaskSnapshot_QueuedWithProjectRootShowsRoutingHint(t *testing.T) {
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:      "task-queued",
			Status:      "queued",
			ProjectRoot: "/Users/dev/myproject",
		},
	}
	raw := readTaskStatusFixture(t, sq, "task-queued", "default")

	var resp map[string]any
	text := raw
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	hint, ok := resp["hint"].(string)
	if !ok || hint == "" {
		t.Fatalf("expected non-empty hint, got: %v", resp["hint"])
	}
	if !strings.Contains(hint, "No worker with matching project_root") {
		t.Errorf("hint should call out missing matching project_root, got: %q", hint)
	}
	if !strings.Contains(hint, "/Users/dev/myproject") {
		t.Errorf("hint should include the target project_root, got: %q", hint)
	}
	if !strings.Contains(hint, "worker action=list view=execution") {
		t.Errorf("hint should point to worker action=list view=execution, got: %q", hint)
	}
}

func TestTaskSnapshot_QueuedWithoutProjectRootKeepsGenericHint(t *testing.T) {
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID: "task-queued-noroot",
			Status: "queued",
		},
	}
	raw := readTaskStatusFixture(t, sq, "task-queued-noroot", "default")

	var resp map[string]any
	text := raw
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	hint, ok := resp["hint"].(string)
	if !ok || !strings.Contains(hint, "Task is queued but no worker has picked it up") {
		t.Errorf("expected generic queued hint, got: %v", resp["hint"])
	}
}

func TestDaemonResult_MissingTaskID(t *testing.T) {
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{Status: "completed"},
	}
	tool := newResultTool(sq, nil)

	result := callDaemonTool(t, tool, map[string]any{
		"action": "result",
	})

	if !result.IsError {
		t.Fatal("expected error for missing task_id")
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, "task_id is required") {
		t.Errorf("error should mention task_id requirement, got: %s", text)
	}
}

func TestDaemonResult_NoStatusQuerier(t *testing.T) {
	tool := mcp.NewDaemonTool(nil)
	// No status querier set

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-123",
	})

	if !result.IsError {
		t.Fatal("expected error when no status querier configured")
	}
	text := daemonResultText(t, result)
	if text != "result unavailable: no remote task status provider configured" {
		t.Errorf("error should name the missing status provider, got: %s", text)
	}
}

func TestDaemonResult_PatchDownloadError(t *testing.T) {
	completedAt := time.Now()
	sq := &mockStatusQuerier{
		result: &mcp.TaskStatusResult{
			TaskID:      "task-dl-err",
			Status:      "completed",
			Output:      "done",
			CompletedAt: &completedAt,
		},
	}
	pd := &mockPatchDownloader{
		err: fmt.Errorf("connection refused"),
	}

	tool := newResultTool(sq, pd)
	result := callDaemonTool(t, tool, map[string]any{
		"action":  "result",
		"task_id": "task-dl-err",
	})

	// Should still succeed — download error is non-fatal.
	if result.IsError {
		t.Fatalf("expected success (download error is non-fatal), got error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	msg, ok := resp["message"].(string)
	if !ok || !strings.Contains(msg, "patch download failed") {
		t.Errorf("expected download failure message, got: %v", resp["message"])
	}
	if !strings.Contains(msg, "connection refused") {
		t.Errorf("expected error detail in message, got: %s", msg)
	}
}

// Suppress unused import warnings — executor is used indirectly via newTestRegistry.
var _ = executor.ExecutorConfig{}

func TestDaemonRemoteCapabilityRefusals(t *testing.T) {
	reg := newTestRegistry(t, nil)
	for _, tc := range []struct {
		action string
		deps   mcp.DaemonToolDeps
		want   string
	}{
		{action: "apply", want: "apply unavailable: no remote task status provider configured"},
		{action: "apply", deps: mcp.DaemonToolDeps{StatusQuerier: &mockStatusQuerier{}}, want: "apply unavailable: no patch downloader configured"},
		{action: "output", want: "output unavailable: no remote task status provider configured"},
		{action: "metrics", want: "metrics unavailable: no daemon metrics provider configured"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			tool := newAdhocDaemonTool(reg, tc.deps)
			result := callDaemonTool(t, tool, map[string]any{"action": tc.action, "task_id": "task"})
			if text := daemonResultText(t, result); !result.IsError || text != tc.want {
				t.Fatalf("isError=%v, response=%q; want %q", result.IsError, text, tc.want)
			}
		})
	}
}

func readTaskStatusFixture(t *testing.T, sq mcp.TaskStatusQuerier, id, verbosity string) string {
	t.Helper()
	report, err := mcp.ReadTaskExecutionSnapshot(t.Context(), id, coreexec.ParseVerbosity(verbosity), sq, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
