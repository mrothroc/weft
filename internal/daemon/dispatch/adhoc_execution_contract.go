package dispatch

import (
	"errors"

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
			PrivateStore: true, BaseDir: layout.Workspaces(), SourceRoot: p.input.Root,
			PrivateCommitName: p.commitIdentity.Name(), PrivateCommitEmail: p.commitIdentity.Email(),
		}
		if p.fix != nil {
			config.StartCommit = p.fix.Result.HeadCommit
			config.StartResult = &p.fix.Result
			config.ExpectedSourceHead = p.fix.SourceHead
		}
		if p.rangePredecessor != nil {
			config.StartCommit = p.rangePredecessor.Result.HeadCommit
			config.StartResult = &p.rangePredecessor.Result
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
	return runtimepath.OwnManagedProvisioner(layout, managed), nil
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
