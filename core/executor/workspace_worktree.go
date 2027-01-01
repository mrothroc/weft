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

	"wefthq.dev/weft/core/gitcompat"
)

// worktreeProvisioner serializes Git metadata changes for a repository.

type worktreeProvisioner struct{}

// VerifiesTeardown opts worktree into post-Cleanup existence checks.
// Cleanup is responsible for removing the worktree directory.
func (p *worktreeProvisioner) VerifiesTeardown() {}

var _ TeardownVerifier = (*worktreeProvisioner)(nil)

func (p *worktreeProvisioner) Provision(ctx context.Context, opts ProvisionOpts) (*Workspace, error) {
	if err := validateTaskID(opts.TaskID); err != nil {
		return nil, err
	}
	if opts.RepoURL == "" {
		return nil, errors.New("worktree mode requires RepoURL pointing to an existing local repo")
	}
	if err := validateGitArg("RepoURL", opts.RepoURL); err != nil {
		return nil, err
	}
	if err := validateGitArg("Branch", opts.Branch); err != nil {
		return nil, err
	}

	id, err := generateID()
	if err != nil {
		return nil, fmt.Errorf("generate workspace id: %w", err)
	}

	branch := opts.Branch
	if branch == "" {
		branch = fmt.Sprintf("weft-ws-%s", opts.TaskID)
	}

	worktreeDir, err := os.MkdirTemp("", fmt.Sprintf("weft-wt-%s-%s-", opts.TaskID, id[:8]))
	if err != nil {
		return nil, fmt.Errorf("create worktree temp dir: %w", err)
	}
	// Remove the pre-created dir so git worktree add can create it.
	_ = os.Remove(worktreeDir)

	unlock, err := lockWorktreeRepository(ctx, opts.RepoURL)
	if err != nil {
		return nil, err
	}
	defer unlock()
	cmd := exec.CommandContext(ctx, "git", "-C", opts.RepoURL, "worktree", "add", "-b", branch, "--", worktreeDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("git worktree add: %w\n%s", err, out)
	}

	return &Workspace{
		ID:      id,
		Mode:    ModeWorktree,
		RootDir: worktreeDir,
		TaskID:  opts.TaskID,
		RepoURL: opts.RepoURL,
	}, nil
}

// Cleanup reports Git refusal without deleting the directory behind Git's
// back. A missing directory may still have a registration: remove that exact
// entry on retry, never prune unrelated worktrees. Branch refs are retained.
func (p *worktreeProvisioner) Cleanup(ctx context.Context, ws *Workspace) error {
	if ws == nil || ws.RootDir == "" {
		return nil
	}
	if ws.RepoURL == "" {
		return errors.New("worktree cleanup requires the original repository path")
	}
	if err := validateGitArg("RepoURL", ws.RepoURL); err != nil {
		return err
	}
	unlock, err := lockWorktreeRepository(ctx, ws.RepoURL)
	if err != nil {
		return err
	}
	defer unlock()
	return cleanupWorktreeLocked(ctx, ws, true)
}

// cleanupWorktreeLocked performs checked teardown.
// The caller already holds the repository lock.
func cleanupWorktreeLocked(ctx context.Context, ws *Workspace, force bool) error {
	registered, err := worktreeRegistered(ctx, ws.RepoURL, ws.RootDir)
	if err != nil {
		return err
	}
	if !registered {
		if _, err := os.Stat(ws.RootDir); os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("worktree directory %q is not registered; retaining it", ws.RootDir)
	}
	args := []string{"-C", ws.RepoURL, "worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	// #nosec G204 -- Git and its operation are fixed. The checked root is passed after the option delimiter.
	cmd := exec.CommandContext(ctx, "git", append(args, "--", ws.RootDir)...)
	if ctx.Value(privateGitKey{}) != nil {
		cmd.Env = privateEnv()
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("git worktree remove: %w\n%s", err, out)
	}
	registered, err = worktreeRegistered(ctx, ws.RepoURL, ws.RootDir)
	if err != nil {
		return err
	}
	if registered {
		return fmt.Errorf("git worktree remove left registration for %q", ws.RootDir)
	}
	return nil
}

func worktreeRegistered(ctx context.Context, repo, root string) (bool, error) {
	want, err := canonicalWorktreePath(root)
	if err != nil {
		return false, err
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "worktree", "list", "--porcelain", "-z")
	if ctx.Value(privateGitKey{}) != nil {
		cmd.Env = privateEnv()
	}
	if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
		return false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return false, fmt.Errorf("git worktree list: %w\n%s%s", err, out, stderr.Bytes())
	}
	for _, line := range strings.Split(string(out), "\x00") {
		path, ok := strings.CutPrefix(line, "worktree ")
		if !ok || path == "" {
			continue
		}
		got, err := canonicalWorktreePath(path)
		if err != nil {
			// An inaccessible unrelated tree must not block targeted cleanup.
			continue
		}
		if got == want {
			return true, nil
		}
	}
	return false, nil
}

func canonicalWorktreePath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	// Resolve the existing ancestor, including a symlinked temp directory, when
	// the worktree itself has already disappeared.
	ancestor := absolute
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(ancestor)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.ToSlash(filepath.Clean(resolved)), nil
		}
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("resolve worktree path: %w", err)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("resolve worktree path: %w", err)
		}
		missing = append(missing, filepath.Base(ancestor))
		ancestor = parent
	}
}
