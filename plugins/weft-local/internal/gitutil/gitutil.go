// Package gitutil centralizes the mechanics of running git subprocesses for
// plugin-side gates/inspectors.
//
// Policy, including timeout duration and fail-open vs fail-closed handling,
// stays with each caller. E1 characterization anchors lock the per-caller
// policies and E3 adjudicates any unification.
package gitutil

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Error describes a failed git subprocess invocation.
type Error struct {
	// Args are the git args without the leading "git".
	Args []string
	// Stderr is trimmed stderr from the git subprocess.
	Stderr string
	// Stdout can carry porcelain status even when git exits nonzero.
	Stdout string
	// Err is the underlying exec or context error.
	Err error
}

func (e *Error) Error() string {
	return fmt.Sprintf("git %s: %v (stderr: %s)", strings.Join(e.Args, " "), e.Err, e.Stderr)
}

func (e *Error) Unwrap() error { return e.Err }

// RunGit runs git with args in dir and returns stdout.
func RunGit(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	return RunGitCommand(cmd)
}

// RunGitCommand uses the caller's Git command settings, including context,
// stdin and environment, and retains both streams on failure.
func RunGitCommand(cmd *exec.Cmd) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", &Error{
			Args:   cmd.Args[1:],
			Stderr: strings.TrimSpace(stderr.String()),
			Stdout: stdout.String(),
			Err:    err,
		}
	}
	return stdout.String(), nil
}
