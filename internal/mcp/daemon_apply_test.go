package mcp_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/mcp"
)

const filePatch = "diff --git a/file.txt b/file.txt\n--- a/file.txt\n+++ b/file.txt\n@@ -1 +1 @@\n-old\n+new\n"

func TestDaemonApply_PreviewShowsStatsWithoutApplying(t *testing.T) {
	repo := initGitRepo(t, "old\n")
	tool := newApplyTool(t, repo, &mcp.PatchDownloadResult{
		PatchContent: []byte(filePatch),
		ObjectPath:   "tenant/task/result.patch",
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "apply",
		"task_id": "task-123",
		"preview": true,
	})
	if result.IsError {
		t.Fatalf("expected preview success, got error: %s", daemonResultText(t, result))
	}

	var resp map[string]any
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp["applied"] != false {
		t.Fatalf("applied = %v, want false", resp["applied"])
	}
	if !strings.Contains(resp["patch_stat"].(string), "1 insertion") {
		t.Fatalf("patch_stat = %q, want insertion summary", resp["patch_stat"])
	}
	if got := readFile(t, filepath.Join(repo, "file.txt")); got != "old\n" {
		t.Fatalf("file content = %q, want unchanged old", got)
	}
	if status := gitOutput(t, repo, "status", "--porcelain"); status != "" {
		t.Fatalf("repo should remain clean after preview, status: %q", status)
	}
}

func TestDaemonApply_AppliesPatchAndListsModifiedFiles(t *testing.T) {
	repo := initGitRepo(t, "old\n")
	tool := newApplyTool(t, repo, &mcp.PatchDownloadResult{
		PatchContent: []byte(filePatch),
		ObjectPath:   "tenant/task/result.patch",
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "apply",
		"task_id": "task-123",
	})
	if result.IsError {
		t.Fatalf("expected apply success, got error: %s", daemonResultText(t, result))
	}

	var resp struct {
		Applied       bool     `json:"applied"`
		ModifiedFiles []string `json:"modified_files"`
		Message       string   `json:"message"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !resp.Applied {
		t.Fatal("applied = false, want true")
	}
	if len(resp.ModifiedFiles) != 1 || resp.ModifiedFiles[0] != "file.txt" {
		t.Fatalf("modified_files = %#v, want [file.txt]", resp.ModifiedFiles)
	}
	if got := readFile(t, filepath.Join(repo, "file.txt")); got != "new\n" {
		t.Fatalf("file content = %q, want new", got)
	}
}

func TestDaemonApply_DirtyRepoReturnsGuidance(t *testing.T) {
	repo := initGitRepo(t, "old\n")
	// Modify a tracked file to create uncommitted changes.
	// ensureGitClean uses -uno (ignores untracked), so only tracked changes trigger the error.
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("modified\n"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}
	tool := newApplyTool(t, repo, &mcp.PatchDownloadResult{PatchContent: []byte(filePatch)})

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "apply",
		"task_id": "task-123",
	})
	if !result.IsError {
		t.Fatal("expected dirty repo error")
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, "uncommitted changes") || !strings.Contains(text, "commit or stash") {
		t.Fatalf("error should guide commit/stash, got: %s", text)
	}
}

func TestDaemonApply_ConflictReturnsThreeWayGuidance(t *testing.T) {
	repo := initGitRepo(t, "other\n")
	tool := newApplyTool(t, repo, &mcp.PatchDownloadResult{PatchContent: []byte(filePatch)})

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "apply",
		"task_id": "task-123",
	})
	if !result.IsError {
		t.Fatal("expected conflict error")
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, "did not apply cleanly") || !strings.Contains(text, "git apply --3way") {
		t.Fatalf("error should include conflict guidance, got: %s", text)
	}
}

func newApplyTool(t *testing.T, repo string, patch *mcp.PatchDownloadResult) *mcp.DaemonTool {
	t.Helper()
	completedAt := time.Now()
	sq := &mockStatusQuerier{result: &mcp.TaskStatusResult{
		TaskID:      "task-123",
		Status:      "completed",
		CompletedAt: &completedAt,
	}}
	return mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{
		ProjectRoot:     repo,
		StatusQuerier:   sq,
		PatchDownloader: &mockPatchDownloader{result: patch},
	})
}

func initGitRepo(t *testing.T, content string) string {
	t.Helper()
	repo := t.TempDir()
	runGitTest(t, repo, "init")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte(content), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	runGitTest(t, repo, "add", "file.txt")
	runGitTest(t, repo, "-c", "user.name=Test User", "-c", "user.email=test@example.com", "commit", "-m", "init")
	return repo
}

func gitOutput(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func runGitTest(t *testing.T, repo string, args ...string) {
	t.Helper()
	_ = gitOutput(t, repo, args...)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	return string(b)
}
