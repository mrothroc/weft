package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type fleetGitManagedSource struct {
	adapter *FleetGitAdapter
}

type fleetWorktreeGitKey struct{}

func (f *fleetGitManagedSource) gitContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, fleetWorktreeGitKey{}, f.adapter)
}

// NewFleetGitWorktreeProvisioner binds worker Git configuration only. Each
// Provision takes its descriptor from the admitted lease and performs no
// transfer until that descriptor and acquisition have been checked.
func NewFleetGitWorktreeProvisioner(base string, config FleetGitConfig) (LeaseWorkspaceProvisioner, error) {
	adapter, err := NewFleetGitAdapter(config)
	if err != nil {
		return nil, err
	}
	provisioner, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		return nil, err
	}
	managed := provisioner.(*managedWorktreeProvisioner)
	managed.fleet = &fleetGitManagedSource{adapter: adapter}
	return managed, nil
}

// admit checks the lease's fleet inputs before any transfer.
func (f *fleetGitManagedSource) admit(opts ProvisionOpts, captured LeaseRef) (*fleetGitPublication, error) {
	if opts.FleetGit == nil {
		return nil, errors.New("managed fleet worktree requires the lease's Git descriptor")
	}
	if opts.Run.RunID != opts.RunID || opts.Run.Lease != opts.Lease || opts.Run.Lease != captured {
		return nil, errors.New("managed fleet worktree requires the captured matching run")
	}
	if err := opts.FleetGit.Validate(opts.Run, f.adapter.config.Endpoints); err != nil {
		return nil, err
	}
	return &fleetGitPublication{adapter: f.adapter, run: opts.Run, descriptor: *opts.FleetGit}, nil
}

func (p *managedWorktreeProvisioner) commonDirectory(ctx context.Context, repo string) (string, error) {
	if p.fleet == nil {
		return worktreeCommonDirectory(ctx, repo)
	}
	common, err := p.fleet.adapter.read(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(common)
}

func (p *managedWorktreeProvisioner) lockRepository(ctx context.Context, repo, common string) (func(), error) {
	if p.fleet == nil {
		return lockWorktreeRepository(ctx, repo)
	}
	return lockWorktreeCommonDirectory(ctx, common)
}

func (p *managedWorktreeProvisioner) lockWorkspaceRecord(ctx context.Context, ws *Workspace) (func(), error) {
	if p.fleet == nil || ws.ManagedIdentity != nil {
		return lockWorkspaceRecord(ctx, ws)
	}
	// Partial allocations lack the published identity. Resolve their common
	// directory through the fleet process runner before recording a hold.
	common, err := p.commonDirectory(ctx, ws.RepoURL)
	if err != nil {
		return nil, &WorkspaceResultRecoveryError{Err: err}
	}
	return lockWorktreeRecordDirectory(ctx, common, ws.ID)
}

func (p *managedWorktreeProvisioner) validateReadiness(ctx context.Context, ws *Workspace, ref LeaseRef, common, branch, base string) error {
	if p.fleet == nil {
		return ValidateWorkspaceReadiness(ctx, ws, ref, true)
	}
	record, err := managedWorkspaceIdentity(ws, ref)
	if err != nil {
		return err
	}
	if record.CommonDir != common || record.BaseCommit != base || "refs/heads/"+record.Branch != branch {
		return errors.New("fleet worktree record no longer matches its allocation")
	}
	unlock, err := lockWorktreeCommonDirectory(ctx, common)
	if err != nil {
		return err
	}
	defer unlock()
	checkout, err := inspectManagedCheckout(ctx, ws.RootDir, common, branch, base, false, p.fleet.adapter.read)
	if err != nil {
		return err
	}
	if checkout.head != base || checkout.branch != branch {
		return errors.New("fleet worktree did not open at the frozen base and allocated branch")
	}
	registered, err := p.worktreeRegistered(ctx, common, ws.RootDir)
	if err != nil {
		return err
	}
	if !registered {
		return errors.New("fleet worktree Git registration is missing")
	}
	return nil
}

func (p *managedWorktreeProvisioner) worktreeRegistered(ctx context.Context, repo, root string) (bool, error) {
	if p.fleet == nil {
		return worktreeRegistered(ctx, repo, root)
	}
	out, err := p.fleet.adapter.read(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	for field := range strings.SplitSeq(out, "\x00") {
		if field == "worktree "+root {
			return true, nil
		}
	}
	return false, nil
}

func (p *managedWorktreeProvisioner) removeWorktreeLocked(ctx context.Context, ws *Workspace, force bool) error {
	if p.fleet == nil {
		return cleanupWorktreeLocked(ctx, ws, force)
	}
	registered, err := p.worktreeRegistered(ctx, ws.RepoURL, ws.RootDir)
	if err != nil {
		return err
	}
	if !registered {
		if _, err := os.Lstat(ws.RootDir); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("fleet worktree %q remains without a Git registration", ws.RootDir)
	}
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	if _, err := p.fleet.adapter.read(ctx, ws.RepoURL, append(args, "--", ws.RootDir)...); err != nil {
		return err
	}
	registered, err = p.worktreeRegistered(ctx, ws.RepoURL, ws.RootDir)
	if err != nil {
		return err
	}
	if registered {
		return errors.New("fleet worktree remove left a Git registration")
	}
	return VerifyTeardown(ws.RootDir)
}
