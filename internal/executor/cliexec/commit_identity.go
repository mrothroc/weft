package cliexec

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/config"
)

type runCommitIdentityKey struct{}

// WithRunCommitIdentity freezes host configuration for the run. Only a verified
// managed invocation can apply it to a child process.
func WithRunCommitIdentity(ctx context.Context, id config.CommitIdentity) context.Context {
	return context.WithValue(ctx, runCommitIdentityKey{}, id)
}

func managedCommitEnv(ctx context.Context, inv Invocation) ([]string, error) {
	facts, managed := ctx.Value(managedLaunchGitKey{}).(executor.ManagedWorkspaceGit)
	if !managed {
		return nil, nil
	}
	root := inv.GitWorkspace
	if root == "" {
		root = inv.Dir
	}
	if root == "" || facts.RootDir != root {
		return nil, errors.New("managed commit identity requires the verified workspace")
	}
	id, ok := ctx.Value(runCommitIdentityKey{}).(config.CommitIdentity)
	if !ok {
		// Direct registry users without host configuration still get deterministic attribution.
		id = config.DefaultCommitIdentity()
	}
	if id == (config.CommitIdentity{}) {
		return nil, errors.New("managed.commit_identity is unavailable")
	}
	return []string{
		"GIT_AUTHOR_NAME=" + id.Name(), "GIT_AUTHOR_EMAIL=" + id.Email(),
		"GIT_COMMITTER_NAME=" + id.Name(), "GIT_COMMITTER_EMAIL=" + id.Email(),
	}, nil
}
