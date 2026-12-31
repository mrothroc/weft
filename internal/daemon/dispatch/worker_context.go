package dispatch

import (
	"context"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
)

// validateGateContext resolves the effective definition and execution mode,
// then runs the worker gate-context check with the given validator.
func (s *Service) validateGateContext(ctx context.Context, wf *executor.WorkflowSpec, placement string, contract executor.TaskContract, plan *worker.WorkflowRangePlan, validator worker.GateContextValidator) (*process.ProcessDefinition, error) {
	if wf == nil || validator == nil {
		return nil, nil
	}
	def, err := wf.EffectiveDefinition()
	if err != nil {
		return nil, err
	}
	mode, err := executor.ExecutionModeForPlacement(placement, def, contract, wf.StartState, wf.TargetState)
	if err != nil {
		return nil, err
	}
	if err := worker.ValidateWorkerGateContext(ctx, def, wf.StartState, wf.TargetState, mode, plan, validator); err != nil {
		return nil, err
	}
	return def, nil
}

// The submitting host can check only executions using its selected providers.
// Remote queues repeat the authoritative check at the executing worker's load.
func (s *Service) validateWorkflowGateContext(ctx context.Context, wf *executor.WorkflowSpec, placement string, contract executor.TaskContract, plan *worker.WorkflowRangePlan) error {
	_, err := s.validateGateContext(ctx, wf, placement, contract, plan, s.deps.GateContextValidator)
	return err
}
func (s *Service) validatePoolGateContext(ctx context.Context, wf *WorkflowEnqueueSpec, contract daemonproto.EnqueueContract) error {
	if wf == nil {
		return nil
	}
	return s.validateWorkflowGateContext(ctx, wf, "pool", executor.TaskContract{ExecutionSettingsVersion: contract.ExecutionSettingsVersion, ExecutorOptions: contract.ExecutorOptions, ExecutorDefaults: contract.ExecutorDefaults}, nil)
}
