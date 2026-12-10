package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// LockWorktreeAllocation serializes a caller-owned allocation in a private
// directory. Callers keep this lock separate from the repository metadata lock.
func LockWorktreeAllocation(ctx context.Context, directory string) (func(), error) {
	return lockWorktreeDirectoryFile(ctx, directory, "allocation.lock")
}

// AddDetachedWorktree checks out a caller-pinned commit with no branch write.
func AddDetachedWorktree(ctx context.Context, repo, root, commit string) error {
	if !validResultObjectID(commit) {
		return errors.New("detached worktree requires a full object ID")
	}
	common, err := detachedWorktreeCommonDirectory(ctx, repo, root)
	if err != nil {
		return err
	}
	unlock, err := lockWorktreeCommonDirectory(ctx, common)
	if err != nil {
		return err
	}
	defer unlock()
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "-c", "core.hooksPath="+os.DevNull, "-c", "core.fsmonitor=false",
		"worktree", "add", "--detach", "--", root, commit)
	cmd.Env = append(cmd.Environ(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("add detached worktree: %w: %s", err, out)
	}
	return nil
}

// RemoveDetachedWorktree is checked removal for a disposable allocation whose
// caller has joined its processes and validated the allocation record.
func RemoveDetachedWorktree(ctx context.Context, repo, root string) error {
	common, err := detachedWorktreeCommonDirectory(ctx, repo, root)
	if err != nil {
		return err
	}
	unlock, err := lockWorktreeCommonDirectory(ctx, common)
	if err != nil {
		return err
	}
	defer unlock()
	if info, err := os.Lstat(root); err == nil {
		if !info.IsDir() {
			return errors.New("detached worktree was replaced")
		}
		if marker, err := os.Lstat(filepath.Join(root, ".git")); err != nil || !marker.Mode().IsRegular() {
			return errors.New("detached worktree lacks its linked checkout marker")
		}
		actual, err := worktreeCommonDirectory(ctx, root)
		if err != nil || actual != common {
			return errors.New("detached worktree belongs to another repository")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return cleanupWorktreeLocked(ctx, &Workspace{RepoURL: repo, RootDir: root}, true)
}

func detachedWorktreeCommonDirectory(ctx context.Context, repo, root string) (string, error) {
	common, err := worktreeCommonDirectory(ctx, repo)
	if err != nil {
		return "", err
	}
	return common, ValidateManagedWorktreeLocation(repo, common, root)
}
