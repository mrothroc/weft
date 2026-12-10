// Package worker. workspace_profile.go provides the PersistentProjectProvisioner,
// a generic executor.Provisioner that runs a lease inside a pre-existing git
// worktree rather than a fresh tmp directory. It is domain-neutral: core owns
// no worker taxonomy, so whether a given worker should use this provisioner is
// decided by the host from the worker's labels (see internal/workerlabels), not
// here.
package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
)

// ProjectRootLabel is the WorkerIdentity label key that carries the
// worker's persistent project root. Daemon-mode workers set this to the
// repo root they were started in (see internal/cli/daemon_worker.go).
const ProjectRootLabel = "project_root"

// PersistentProjectProvisioner adapts a pre-existing git worktree to the
// executor.Provisioner contract. Provision returns a Workspace pointing
// at the worker's project_root verbatim — no tmp directory creation, no
// repo materialization. Cleanup is a no-op because the worktree is
// shared across leases (and across sessions with the developer).
//
// Provision validates the worktree on every call so a corrupted or mid-
// rebase repo surfaces as a workspace-failure escalation rather than a
// silent edit into a half-resolved tree.
type PersistentProjectProvisioner struct {
	projectRoot       string
	requiredAdmission bool
	admission         func(context.Context, executor.ProvisionOpts) error
}

// NewPersistentProjectProvisioner returns a Provisioner pinned to the
// given project_root. The root is not validated at construction time so
// the caller can build the provisioner before the path exists (e.g.
// during boot before the worker has fully synced) — validation happens
// inside Provision per lease.
func NewPersistentProjectProvisioner(projectRoot string) *PersistentProjectProvisioner {
	return &PersistentProjectProvisioner{projectRoot: projectRoot}
}

// WithRequiredAdmission returns a per-worker copy. It never changes the
// compatible unbound constructor or caches one lease's permission for another.
func (p *PersistentProjectProvisioner) WithRequiredAdmission(admit func(context.Context, executor.ProvisionOpts) error) (*PersistentProjectProvisioner, error) {
	if admit == nil {
		return nil, errors.New("persistent workspace requires admission callback")
	}
	copy := *p
	copy.requiredAdmission = true
	copy.admission = admit
	return &copy, nil
}

// ProjectRoot returns the worktree path this provisioner is bound to.
// Exposed for diagnostic logging in runWorkerMode.
func (p *PersistentProjectProvisioner) ProjectRoot() string {
	return p.projectRoot
}

// Provision returns the persistent worktree as a Workspace. It does NOT
// create a tmp directory, clone a repo, or download a tarball. The
// returned Workspace.RootDir == projectRoot exactly, so the runtime's
// downstream `cmd.Dir = workspace.RootDir` and the engine adapter's
// per-call workspace argument both land on the live worktree.
// (Pre-Phase-4 this used a SetWorkspace setter on the executor; the
// setter was deleted along with iexecutor.WorkspaceSetter — workspace
// now flows in via Executor.Execute(ctx, workspace, quest).)
//
// Returns a non-nil error when the worktree is missing, not a
// directory, not a git repository, or currently in the middle of a
// merge/rebase/cherry-pick. In those cases the runtime escalates with
// EscalationReasonWorkspaceFailure rather than running the engine
// against a broken tree.
func (p *PersistentProjectProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	if p.requiredAdmission {
		if p.admission == nil {
			return nil, errors.New("persistent workspace admission unavailable")
		}
		if err := p.admission(ctx, opts); err != nil {
			return nil, err
		}
	}
	if p.projectRoot == "" {
		return nil, errors.New("persistent project provisioner: project_root is empty")
	}
	info, err := os.Stat(p.projectRoot)
	if err != nil {
		return nil, fmt.Errorf("persistent project provisioner: stat %s: %w", p.projectRoot, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("persistent project provisioner: %s is not a directory", p.projectRoot)
	}
	gitPath := filepath.Join(p.projectRoot, ".git")
	if _, err := os.Stat(gitPath); err != nil {
		return nil, fmt.Errorf("persistent project provisioner: %s is not a git repository: %w", p.projectRoot, err)
	}
	if state := detectGitOperationInProgress(p.projectRoot); state != "" {
		return nil, fmt.Errorf("persistent project provisioner: %s is mid-%s; resolve before dispatching", p.projectRoot, state)
	}
	return &executor.Workspace{
		ID:      "persistent-" + opts.TaskID,
		Mode:    executor.WorkspaceMode("persistent"),
		RootDir: p.projectRoot,
		TaskID:  opts.TaskID,
	}, nil
}

// Cleanup is a no-op. The worktree is the developer's live checkout —
// blowing it away would destroy uncommitted work and make the worker
// useless for the next lease. The lease lifecycle owns nothing to clean
// up here; any per-task scratch state should live elsewhere.
func (p *PersistentProjectProvisioner) Cleanup(_ context.Context, _ *executor.Workspace) error {
	return nil
}

// Compile-time check: persistent provisioner must satisfy the runtime's
// Provisioner contract so it can be passed to NewWorkerLoop alongside
// the existing tmpdir/tarball provisioners.
var _ executor.Provisioner = (*PersistentProjectProvisioner)(nil)

// detectGitOperationInProgress returns a short label ("rebase",
// "merge", "cherry-pick") when the working tree is mid-operation, or
// "" when it's clean enough to dispatch into. We check for git's well-
// known marker files rather than shelling out to `git status` so the
// check is cheap and doesn't depend on a working git binary at the time
// of dispatch — the same check the runtime ApplyPatch path already
// implicitly relies on.
func detectGitOperationInProgress(projectRoot string) string {
	gitDir := filepath.Join(projectRoot, ".git")
	// `.git` may be a file (worktree pointer) — in that case there's no
	// in-progress state we can detect cheaply, so treat it as clean.
	if info, err := os.Stat(gitDir); err != nil || !info.IsDir() {
		return ""
	}
	markers := []struct {
		path  string
		label string
	}{
		{filepath.Join(gitDir, "rebase-merge"), "rebase"},
		{filepath.Join(gitDir, "rebase-apply"), "rebase"},
		{filepath.Join(gitDir, "MERGE_HEAD"), "merge"},
		{filepath.Join(gitDir, "CHERRY_PICK_HEAD"), "cherry-pick"},
	}
	for _, m := range markers {
		if _, err := os.Stat(m.path); err == nil {
			return m.label
		}
	}
	return ""
}
