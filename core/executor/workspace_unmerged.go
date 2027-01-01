package executor

import (
	"context"
	"errors"
	"os/exec"
)

var (
	ErrStartMissing = errors.New("retained result branch missing")
	ErrStartChanged = errors.New("retained result or source changed")
	ErrStartMerged  = errors.New("source already contains retained result")
)

// ValidateUnmergedStart requires an exact direct local delivery and complete ancestry.
func ValidateUnmergedStart(ctx context.Context, source string, r WorkspaceResultRef, expected string) (string, error) {
	common, err := worktreeCommonDirectory(ctx, source)
	if err != nil || common != r.RepositoryCommonDir {
		return "", ErrContinuityBindingMismatch
	}
	if err = checkDiscardGitLazyFetch(ctx, common); err != nil {
		return "", err
	}
	refs, err := snapshotGitOutput(ctx, common, "for-each-ref", "--format=%(refname)", "--", r.Branch)
	if err != nil {
		return "", err
	}
	if len(refs) == 0 {
		return "", ErrStartMissing
	}
	tip, err := readDirectResultRef(ctx, common, r.Branch)
	if err != nil || tip != r.HeadCommit {
		return "", ErrStartChanged
	}
	if err = ValidateManagedStartResult(ctx, source, &r); err != nil {
		return "", err
	}
	shallow, err := snapshotGitOutput(ctx, common, "rev-parse", "--is-shallow-repository")
	if err != nil || string(shallow) != "false\n" {
		return "", errors.New("incomplete source ancestry")
	}
	head, err := ResolveManagedSourceHead(ctx, source)
	if err != nil {
		return "", err
	}
	_, err = snapshotGitOutput(ctx, common, "merge-base", "--is-ancestor", tip, head)
	if err == nil {
		return "", ErrStartMerged
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return "", err
	}
	if expected != "" && expected != head {
		return "", ErrStartChanged
	}
	return head, nil
}
