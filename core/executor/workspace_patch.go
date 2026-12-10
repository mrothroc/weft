package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// ApplyPatch applies a unified diff patch file to the workspace using git apply.
// The patchPath must be an absolute path to a file containing a unified diff
// (as produced by `git diff`). The workspace must be a git repository.
// Returns an error if git apply fails (e.g., patch doesn't apply cleanly,
// workspace is not a git repo, or git is not available).
func ApplyPatch(ctx context.Context, ws *Workspace, patchPath string) error {
	if ws == nil {
		return errors.New("workspace is nil")
	}
	if patchPath == "" {
		return errors.New("patch path is empty")
	}

	// Verify workspace is a git repo by checking for .git.
	gitDir := filepath.Join(ws.RootDir, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		return fmt.Errorf("workspace %s is not a git repository", ws.RootDir)
	}

	// Apply the patch.
	cmd := exec.CommandContext(ctx, "git", "-C", ws.RootDir, "apply", "--", patchPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git apply failed: %w\n%s", err, out)
	}

	return nil
}

// DownloadAndApplyPatch downloads a patch from a URL and applies it to the
// workspace. It validates the URI against SSRF protections, downloads to a
// temp file, and calls ApplyPatch. The temp file is removed after application.
func DownloadAndApplyPatch(ctx context.Context, ws *Workspace, patchURI string, policy *SecurityPolicy) error {
	if patchURI == "" {
		return nil // no patch to apply
	}

	// Validate URI.
	if err := ValidateTarballURI(patchURI, policy); err != nil {
		return fmt.Errorf("patch URI validation failed: %w", err)
	}

	// Download to temp file.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, patchURI, nil)
	if err != nil {
		return fmt.Errorf("create patch request: %w", err)
	}

	client := ssrfSafeClient(2 * time.Minute)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download patch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("patch download returned status %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp("", "weft-patch-*.diff")
	if err != nil {
		return fmt.Errorf("create temp patch file: %w", err)
	}
	defer func() { _ = os.Remove(tmpFile.Name()) }()

	if _, err := io.Copy(tmpFile, io.LimitReader(resp.Body, maxTarExtractSize)); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write patch file: %w", err)
	}
	_ = tmpFile.Close()

	return ApplyPatch(ctx, ws, tmpFile.Name())
}
