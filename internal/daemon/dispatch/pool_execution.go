package dispatch

import (
	"context"
	"errors"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

const poolRevisionBudget = 10

// Both fresh enqueue and redispatch validate the same staged invocation
// before creating a task or reserving a work session.
func (s *Service) checkPoolStages(wf *WorkflowEnqueueSpec, engine, model string, settings executor.TaskContract) error {
	settings.Model = model
	settings.RevisionBudget = poolRevisionBudget
	if err := checkStageModels(wf, engine, settings); err != nil {
		return err
	}
	return s.checkGateAudit(wf, "pool", engine, settings, nil)
}

// ExecutionContractProvider validates the selected provider's actual execution
// support, separately from run identity and submission-dedup guarantees.
type ExecutionContractProvider interface {
	ValidateExecutionContract(context.Context, EnqueueRequest) error
}

// executionSettingsContract freezes, by value from the attempt's config
// snapshot, the settings contract that stage declarations, outputs or
// explicit options require. Both placements build it here. A request that
// needs none keeps its legacy absent-field contract.
func executionSettingsContract(wf *executor.WorkflowSpec, def *process.ProcessDefinition, engine string, options map[string]string, defaults executor.ExecutionSettingsSnapshot) executor.TaskContract {
	needed := options != nil || defaults.HasOptions(engine)
	if def != nil {
		for _, state := range def.States {
			if state.Execution != nil || len(state.Outputs) > 0 {
				needed = true
			}
		}
	}
	if !needed {
		return executor.TaskContract{}
	}
	contract := freezeExecutionSettings(options, defaults)
	if wf.HasStageOverrides() {
		contract.ExecutionSettingsVersion = executor.StageOverridesVersion
	}
	return contract
}

func freezeExecutionSettings(options map[string]string, defaults executor.ExecutionSettingsSnapshot) executor.TaskContract {
	return executor.TaskContract{ExecutionSettingsVersion: executor.ExecutionSettingsVersion, ExecutorOptions: cloneOptions(options), ExecutorDefaults: defaults.Clone()}
}

// checkStageModels applies the shared native-session model rule
// (executor.CheckStageModels) to a staged request from its mapped cursor. Both
// placements call it before any task, session, workspace or queue effect.
func checkStageModels(wf *executor.WorkflowSpec, engine string, contract executor.TaskContract) error {
	if contract.ExecutionSettingsVersion == 0 || wf == nil || wf.ProcessYAML == "" {
		return nil
	}
	def, err := wf.EffectiveDefinition()
	if err != nil {
		return err
	}
	return executor.CheckStageModels(def, wf.StartState, wf.TargetState, executor.TaskLease{RequiredEngine: engine, Contract: contract})
}

// poolSettingsContract selects what the selected provider serves: the frozen
// v1 contract when it attests staged execution, otherwise the legacy contract,
// unless explicit options require settings. A legacy request still refuses a
// declared stage the run cannot avoid (CheckPoolExecutionRequest), and the
// runner refuses one it reaches at stage entry.
func poolSettingsContract(ctx context.Context, enqueuer TaskEnqueuer, workflow *WorkflowEnqueueSpec, settings executor.TaskContract, explicit, artifacts bool) (executor.TaskContract, error) {
	if settings.ExecutionSettingsVersion == 0 {
		return settings, nil
	}
	err := validatePoolExecution(ctx, enqueuer, EnqueueRequest{Workflow: workflow, Contract: withExecutionSettings(daemonproto.EnqueueContract{}, settings)}, artifacts)
	var refusal *executor.ExecutionPlacementError
	if err == nil || explicit || workflow.HasStageOverrides() || !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionContractUnsupported {
		return settings, err
	}
	return executor.TaskContract{}, nil
}

// withExecutionSettings copies a frozen settings contract onto a pool request.
func withExecutionSettings(contract daemonproto.EnqueueContract, settings executor.TaskContract) daemonproto.EnqueueContract {
	contract.ExecutionSettingsVersion = settings.ExecutionSettingsVersion
	contract.ExecutorOptions = cloneOptions(settings.ExecutorOptions)
	contract.ExecutorDefaults = settings.ExecutorDefaults.Clone()
	return contract
}

type poolRequirements struct{ settings, state, artifacts bool }

func executionRequirements(req EnqueueRequest, artifacts bool) (poolRequirements, error) {
	wanted := poolRequirements{settings: req.Contract.ExecutionSettingsVersion != 0 || req.Contract.ExecutorOptions != nil || req.Contract.ExecutorDefaults != nil}
	// A legacy request is validated against its required stages by
	// CheckPoolExecutionRequest; it asks the provider for nothing.
	if !wanted.settings || req.Workflow == nil || req.Workflow.ProcessYAML == "" {
		return wanted, nil
	}
	def, err := req.Workflow.EffectiveDefinition()
	if err != nil {
		return wanted, err
	}
	for _, stage := range def.States {
		if stage.Execution != nil || len(stage.Outputs) > 0 {
			wanted.settings = true
			wanted.state = true
		}
	}
	if !artifacts || req.deferArtifactCheck {
		return wanted, nil
	}
	stages, err := executor.RequiredAdmissionStages(def, req.Workflow.StartState, req.Workflow.TargetState)
	if err != nil {
		return wanted, err
	}
	for _, stage := range stages {
		if executor.ArtifactHookRequired(stage) {
			wanted.artifacts = true
		}
	}
	if wanted.settings {
		wanted.state = true
	}
	return wanted, nil
}

func executionUnsupported(capability string) error {
	return &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: "pool", Capability: capability}
}

// ValidatePoolExecutionSupport is shared by the protocol and local adapters.
func ValidatePoolExecutionSupport(req EnqueueRequest, settings, state, artifacts int, overrides ...int) error {
	if req.Workflow.HasStageOverrides() && (len(overrides) != 1 || overrides[0] != 1) {
		return executionUnsupported("stage_overrides_v1")
	}
	if err := CheckPoolExecutionRequest(req); err != nil {
		return err
	}
	wanted, err := executionRequirements(req, true)
	if err != nil {
		return err
	}
	if wanted.settings && settings != executor.ExecutionSettingsVersion {
		return executionUnsupported("execution_settings_v1")
	}
	if wanted.state && state != 1 {
		return executionUnsupported("run_state_v1")
	}
	if wanted.artifacts && artifacts != 1 {
		return executionUnsupported("pool_artifact_hooks_v1")
	}
	return nil
}

// ValidatePoolExecution retains requirements at every forwarding/admission edge.
func ValidatePoolExecution(ctx context.Context, enqueuer TaskEnqueuer, req EnqueueRequest) error {
	return validatePoolExecution(ctx, enqueuer, req, true)
}

// validatePoolExecution asks the selected provider whether it serves what the
// request requires. Without artifacts it checks only settings and run state,
// for a request whose start stage is not mapped yet.
func validatePoolExecution(ctx context.Context, enqueuer TaskEnqueuer, req EnqueueRequest, artifacts bool) error {
	if err := CheckPoolExecutionRequest(req); err != nil {
		return err
	}
	wanted, err := executionRequirements(req, artifacts)
	if err != nil {
		return err
	}
	if !wanted.settings && !wanted.state && !wanted.artifacts {
		return nil
	}
	provider, ok := enqueuer.(ExecutionContractProvider)
	if !ok {
		return executionUnsupported("execution_contract")
	}
	if !artifacts {
		// The provider selects required stages from the start. Before the start
		// is mapped, ask only for what the settings contract itself requires.
		if req.Workflow.HasStageOverrides() {
			req.deferArtifactCheck = true
		} else {
			req.Workflow = nil
		}
	}
	return provider.ValidateExecutionContract(ctx, req)
}

func (e *LocalEnqueuer) ValidateExecutionContract(ctx context.Context, req EnqueueRequest) error {
	if e == nil || e.backend == nil {
		return executionUnsupported("execution_contract")
	}
	provider, ok := e.backend.(ExecutionContractProvider)
	if !ok {
		return executionUnsupported("execution_contract")
	}
	return provider.ValidateExecutionContract(ctx, req)
}
