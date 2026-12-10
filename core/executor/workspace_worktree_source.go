package executor

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

// ResolveManagedSourceHead resolves the commit used to allocate managed worktrees.
// Startup may check readiness with it; allocation must resolve the commit again.
func ResolveManagedSourceHead(ctx context.Context, source string) (string, error) {
	return managedGitRead(ctx, source, "rev-parse", "--verify", "HEAD^{commit}")
}

// ManagedSourceHeadUnborn identifies a branch whose reference has no commit.
// Quiet Git exit codes distinguish missing references from operational failures;
// localized diagnostics are never used to classify the repository.
func ManagedSourceHeadUnborn(ctx context.Context, source string) (bool, error) {
	ref, err := managedGitRead(ctx, source, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return false, nil // Detached HEAD has no symbolic branch reference.
		}
		return false, err
	}
	if !strings.HasPrefix(ref, "refs/heads/") {
		return false, nil
	}
	_, err = managedGitRead(ctx, source, "rev-parse", "--verify", "-q", ref)
	if err == nil {
		return false, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return true, nil
	}
	return false, err
}
