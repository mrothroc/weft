package mcp

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

type applyResponse struct {
	TaskID        string   `json:"task_id"`
	Preview       bool     `json:"preview"`
	Applied       bool     `json:"applied"`
	Repository    string   `json:"repository"`
	PatchStat     string   `json:"patch_stat,omitempty"`
	PatchObject   string   `json:"patch_object,omitempty"`
	PatchSize     int      `json:"patch_size,omitempty"`
	ModifiedFiles []string `json:"modified_files,omitempty"`
	Message       string   `json:"message"`
}

func (t *DaemonTool) handleApply(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t.queue.statusQuerier == nil {
		return gomcp.NewToolResultError("apply unavailable: no remote task status provider configured"), nil
	}
	if t.result.patchDownloader == nil {
		return gomcp.NewToolResultError("apply unavailable: no patch downloader configured"), nil
	}

	taskID, _ := req.Params.Arguments["task_id"].(string)
	if taskID == "" {
		return gomcp.NewToolResultError("invalid: task_id is required for apply action"), nil
	}
	preview := boolArg(req.Params.Arguments["preview"])

	repoRoot, err := resolveApplyRepoRoot(ctx, t.dispatch.projectRoot)
	if err != nil {
		return gomcp.NewToolResultError(err.Error()), nil
	}
	if err := ensureGitClean(ctx, repoRoot); err != nil {
		return gomcp.NewToolResultError(err.Error()), nil
	}

	status, err := t.queue.statusQuerier.GetTaskStatus(ctx, taskID)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to get task completion for %s: %v", taskID, err)), nil
	}
	if status.Status != "completed" {
		return gomcp.NewToolResultError(fmt.Sprintf(
			"task %s is not completed (status: %s). Use daemon action=result task_id=%s verbosity=verbose to inspect the task output first.",
			taskID, status.Status, taskID,
		)), nil
	}

	patch, err := t.result.patchDownloader.Download(ctx, taskID)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("failed to download patch for %s: %v", taskID, err)), nil
	}
	if patch == nil || len(patch.PatchContent) == 0 {
		return gomcp.NewToolResultError(fmt.Sprintf("task %s has no patch artifact to apply", taskID)), nil
	}

	stat, err := gitApplyPreview(ctx, repoRoot, patch.PatchContent)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf(
			"patch preview failed for task %s: %v\nManual recovery: save the patch from daemon action=result task_id=%s verbosity=verbose and try git apply --3way <patch-file>.",
			taskID, err, taskID,
		)), nil
	}
	if stat == "" {
		stat = patch.StatSummary
	}

	resp := applyResponse{
		TaskID:      taskID,
		Preview:     preview,
		Applied:     false,
		Repository:  repoRoot,
		PatchStat:   stat,
		PatchObject: patch.ObjectPath,
		PatchSize:   len(patch.PatchContent),
	}
	if preview {
		resp.Message = "preview only; local repository was not modified"
		return JsonResult(resp)
	}

	if err := gitApplyPatch(ctx, repoRoot, patch.PatchContent); err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf(
			"patch did not apply cleanly for task %s: %v\nResolve manually by downloading the patch with daemon action=result task_id=%s verbosity=verbose, then try git apply --3way <patch-file>.",
			taskID, err, taskID,
		)), nil
	}

	files, err := gitDiffNameOnly(ctx, repoRoot)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("patch applied, but failed to list modified files: %v", err)), nil
	}
	resp.Applied = true
	resp.ModifiedFiles = files
	resp.Message = "patch applied successfully"
	return JsonResult(resp)
}

func boolArg(v any) bool {
	b, _ := v.(bool)
	return b
}

func resolveApplyRepoRoot(ctx context.Context, configuredRoot string) (string, error) {
	root := configuredRoot
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("failed to determine working directory: %w", err)
		}
		root = wd
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("invalid repository root %q: %w", root, err)
	}

	out, err := runGit(ctx, absRoot, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("apply requires a git repository at %s: %w", absRoot, err)
	}
	return strings.TrimSpace(out), nil
}

func ensureGitClean(ctx context.Context, repoRoot string) error {
	// Use -uno to ignore untracked files — they don't conflict with
	// applying a patch to tracked files. Without this, any untracked
	// directory (tmp/, vendor/, etc.) blocks apply unnecessarily.
	out, err := runGit(ctx, repoRoot, nil, "status", "--porcelain", "-uno")
	if err != nil {
		return fmt.Errorf("failed to check git status: %w", err)
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("local repository has uncommitted changes; commit or stash them before running daemon action=apply")
	}
	return nil
}

func gitApplyPreview(ctx context.Context, repoRoot string, patch []byte) (string, error) {
	out, err := runGit(ctx, repoRoot, patch, "apply", "--stat", "--summary", "-")
	if err != nil {
		return "", fmt.Errorf("git apply --stat failed: %w", err)
	}
	return strings.TrimSpace(out), nil
}

func gitApplyPatch(ctx context.Context, repoRoot string, patch []byte) error {
	_, err := runGit(ctx, repoRoot, patch, "apply", "-")
	if err != nil {
		return fmt.Errorf("git apply failed: %w", err)
	}
	return nil
}

func gitDiffNameOnly(ctx context.Context, repoRoot string) ([]string, error) {
	out, err := runGit(ctx, repoRoot, nil, "diff", "--name-only")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	files := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			files = append(files, line)
		}
	}
	return files, nil
}

func runGit(ctx context.Context, repoRoot string, stdin []byte, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repoRoot}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			return "", err
		}
		return "", fmt.Errorf("%w: %s", err, text)
	}
	return text, nil
}
