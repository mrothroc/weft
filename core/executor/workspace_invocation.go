package executor

import (
	"context"
	"errors"
)

// ManagedWorkspaceGit describes the current acquisition's Git locations. It is
// invocation-local evidence, not lease authority or a serialized permission.
type ManagedWorkspaceGit struct {
	SourceCommonDir                                string
	PrivateStore                                   bool
	RootDir, SourceRoot, CommonDir, GitDir, Branch string
}

type managedWorkspaceInvocationKey struct{}

type managedWorkspaceInvocation struct {
	workspace *Workspace
	lease     LeaseRef
}

func withManagedWorkspaceInvocation(ctx context.Context, ws *Workspace, lease LeaseRef) context.Context {
	invocation := managedWorkspaceInvocation{lease: lease}
	if ws != nil && ws.ManagedIdentity != nil {
		copy := *ws
		identity := *ws.ManagedIdentity
		identity.result = nil
		copy.ManagedIdentity, copy.Metadata = &identity, nil
		invocation.workspace = &copy
	}
	// Explicit absence prevents a nested/unmanaged invocation inheriting a grant.
	return context.WithValue(ctx, managedWorkspaceInvocationKey{}, invocation)
}

// ResolveManagedWorkspaceGit validates the captured managed acquisition and its
// actual private Git directory. An unmanaged call returns nil without Git I/O.
// Consumers opt in: engines that do not use these facts retain their behavior.
// Dirty work is allowed here; only final result capture requires a clean commit.
func ResolveManagedWorkspaceGit(ctx context.Context, workDir string) (*ManagedWorkspaceGit, error) {
	invocation, _ := ctx.Value(managedWorkspaceInvocationKey{}).(managedWorkspaceInvocation)
	if invocation.workspace == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeLockTimeout)
	defer cancel()
	if workDir != invocation.workspace.RootDir {
		return nil, &WorkspaceResultRecoveryError{RootDir: invocation.workspace.RootDir, Err: errors.New("managed invocation working directory mismatch")}
	}
	facts, err := inspectManagedWorkspace(ctx, invocation.workspace, invocation.lease, inspectInvocation)
	if err != nil {
		return nil, &WorkspaceResultRecoveryError{RootDir: invocation.workspace.RootDir, Err: err}
	}
	return facts.Git, nil
}
