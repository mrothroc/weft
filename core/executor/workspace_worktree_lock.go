package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/gitcompat"
)

const worktreeLockTimeout = 30 * time.Second

// lockWorktreeRepository uses the common directory, so primary, linked and
// detached checkouts share one cross-process lock. Never unlink the lock file:
// waiters must keep locking the same inode. Only Git metadata operations belong
// inside this lock; execution and reporting must remain outside it.
func lockWorktreeRepository(ctx context.Context, repo string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, worktreeLockTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	common, err := worktreeCommonDirectory(ctx, repo)
	if err != nil {
		return nil, err
	}
	return lockWorktreeCommonDirectory(ctx, common)
}

// lockWorktreeCommonDirectory accepts a caller-verified canonical common dir.
// It shares the same lock inode/protocol without resolving that directory again.
func lockWorktreeCommonDirectory(ctx context.Context, common string) (func(), error) {
	return lockWorktreeDirectoryFile(ctx, common, "weft-worktree.lock")
}

// Record mutations share an acquisition-specific inode in the common directory.
// Git operations must not consume the short renewal-recorder deadline.
func lockWorktreeRecordDirectory(ctx context.Context, common, id string) (func(), error) {
	if !validManagedWorkspaceID(id) {
		return nil, errors.New("invalid workspace record lock identity")
	}
	nonblocking, _ := ctx.Value(nonblockingEffectRecoveryLockKey{}).(bool)
	return worktreeDirectoryFileLock(ctx, common, "weft-record-"+id+".lock", !nonblocking)
}

func lockWorktreeDirectoryFile(ctx context.Context, common, name string) (func(), error) {
	return worktreeDirectoryFileLock(ctx, common, name, true)
}

var errWorktreeLockBusy = errors.New("worktree record lock busy")

func worktreeDirectoryFileLock(ctx context.Context, common, name string, wait bool) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeLockTimeout)
	defer cancel()
	f, err := os.OpenFile(filepath.Join(common, name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open worktree lock: %w", err)
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("acquire worktree lock: %w", err)
		}
		acquired, err := tryWorktreeFileLock(f)
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("acquire worktree lock: %w", err)
		}
		if acquired {
			return func() { _ = f.Close() }, nil
		}
		if !wait {
			_ = f.Close()
			return nil, errWorktreeLockBusy
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func worktreeCommonDirectory(ctx context.Context, repo string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if ctx.Value(privateGitKey{}) != nil {
		cmd.Env = privateEnv()
	}
	if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
		return "", err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", fmt.Errorf("resolve git common directory: %w\n%s%s", err, out, stderr.Bytes())
	}
	common, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return "", fmt.Errorf("canonical git common directory: %w", err)
	}
	return common, nil
}
