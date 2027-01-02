package dispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func (p *PreparedDispatch) provisioner(layout runtimepath.Layout) (executor.Provisioner, error) {
	var provider executor.Provisioner
	var err error
	if p.service.deps.Adhoc.Provisioner != nil {
		if p.fix != nil {
			return nil, fixError("FIX_PROVIDER_UNSUPPORTED")
		}
		if p.rangePredecessor != nil {
			return nil, errors.New("certified range continuation requires checked managed provisioning")
		}
		provider, err = p.service.deps.Adhoc.Provisioner(p.input.Root, layout)
	} else {
		config := executor.ManagedWorktreeConfig{
			StartCommit:  p.input.StartCommit,
			PrivateStore: true, BaseDir: layout.Workspaces(), SourceRoot: p.input.Root,
			PrivateCommitName: p.commitIdentity.Name(), PrivateCommitEmail: p.commitIdentity.Email(),
		}
		if p.fix != nil {
			config.StartResult = &p.fix.Result
			config.ExpectedSourceHead = p.fix.SourceHead
		}
		if p.rangePredecessor != nil {
			config.StartResult = &p.rangePredecessor.Result
		}
		if config.StartResult != nil {
			head := config.StartResult.HeadCommit
			if config.StartCommit != "" && config.StartCommit != head {
				return nil, fmt.Errorf("predecessor head %s differs from start commit %s", head, config.StartCommit)
			}
			config.StartCommit = head
		}
		provider, err = executor.NewManagedWorktreeProvisioner(config)
	}
	if err != nil {
		return nil, err
	}
	managed, ok := provider.(executor.LeaseWorkspaceProvisioner)
	if !ok {
		return nil, errors.New("ad hoc execution requires a managed per-lease provisioner")
	}
	managed = runtimepath.OwnManagedProvisioner(layout, managed)
	if p.input.StartCommit != "" {
		managed = pinStart(managed, p.input.StartCommit)
	}
	return managed, nil
}

// Check the actual allocation, including those from injected providers. Keep
// snapshot support across lease scoping so the normal finalizer still owns it.
func pinStart(provider executor.LeaseWorkspaceProvisioner, commit string) executor.LeaseWorkspaceProvisioner {
	pinned := pinnedProvisioner{provider, commit}
	if writer, ok := provider.(executor.WorkspaceSnapshotWriter); ok {
		return struct {
			pinnedProvisioner
			executor.WorkspaceSnapshotWriter
		}{pinned, writer}
	}
	return pinned
}

type pinnedProvisioner struct {
	executor.LeaseWorkspaceProvisioner
	commit string
}

func (p pinnedProvisioner) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	return pinStart(scoped, p.commit), nil
}

func (p pinnedProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err != nil {
		return ws, err
	}
	if ws == nil || ws.ManagedIdentity == nil || ws.RootDir == "" {
		return ws, fmt.Errorf("cannot verify managed worktree for start commit %s", p.commit)
	}
	if base := ws.ManagedIdentity.BaseCommit; base != p.commit {
		return ws, fmt.Errorf("worktree base %s differs from start commit %s", base, p.commit)
	}
	head, err := executor.ResolveManagedSourceHead(ctx, ws.RootDir)
	if err != nil {
		return ws, fmt.Errorf("verify initial HEAD for start commit %s: %w", p.commit, err)
	}
	if head != p.commit {
		return ws, fmt.Errorf("initial HEAD %s differs from start commit %s", head, p.commit)
	}
	return ws, nil
}

func (p *PreparedDispatch) executionContract() (executor.TaskContract, error) {
	var def *process.ProcessDefinition
	if p.workflow != nil && p.workflow.ProcessYAML != "" {
		parsed, err := p.workflow.EffectiveDefinition()
		if err != nil {
			return executor.TaskContract{}, err
		}
		def = parsed
	}
	contract := executionSettingsContract(p.workflow, def, p.input.Executor, p.input.ExecutorOptions, p.config.ExecutorDefaults)
	if p.fix != nil && contract.ExecutionSettingsVersion == 0 {
		contract = freezeExecutionSettings(p.input.ExecutorOptions, p.config.ExecutorDefaults)
	}
	needsSettings := contract.ExecutionSettingsVersion != 0
	_, err := executor.ExecutionModeForPlacement("adhoc", def, contract)
	if err != nil {
		return contract, err
	}
	if needsSettings && p.service.deps.Adhoc.ExecutionSettingsVersion != executor.ExecutionSettingsVersion {
		return contract, &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: "adhoc", Capability: "execution_settings_v1"}
	}
	return contract, nil
}
func (p *PreparedDispatch) frozenExecutionContract() *executor.TaskContract {
	contract, _ := p.executionContract()
	if contract.ExecutionSettingsVersion == 0 {
		return nil
	}
	return &contract
}
