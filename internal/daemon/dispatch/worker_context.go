package dispatch

import (
	"context"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
)

// The submitting host can check only executions using its selected providers.
// Remote queues repeat the authoritative check at the executing worker's load.
func (s *Service) validateWorkflowGateContext(ctx context.Context, wf *executor.WorkflowSpec, placement string, contract executor.TaskContract, plan *worker.WorkflowRangePlan) error {
	if wf == nil || s.deps.GateContextValidator == nil {
		return nil
	}
	def, err := process.ParseProcessYAML([]byte(wf.ProcessYAML))
	if err != nil {
		return err
	}
	mode, err := executor.ExecutionModeForPlacement(placement, def, contract, wf.StartState, wf.TargetState)
	if err != nil {
		return err
	}
	return worker.ValidateWorkerGateContext(ctx, def, wf.StartState, wf.TargetState, mode, plan, s.deps.GateContextValidator)
}
func (s *Service) validatePoolGateContext(ctx context.Context, wf *WorkflowEnqueueSpec, contract daemonproto.EnqueueContract) error {
	if wf == nil {
		return nil
	}
	copy := executor.WorkflowSpec(*wf)
	return s.validateWorkflowGateContext(ctx, &copy, "pool", executor.TaskContract{ExecutionSettingsVersion: contract.ExecutionSettingsVersion, ExecutorOptions: contract.ExecutorOptions, ExecutorDefaults: contract.ExecutorDefaults}, nil)
}
