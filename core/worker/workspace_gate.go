package worker

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// workspaceGateRunner binds flat execution evidence to this run's actual
// managed workspace. The engine's artifact remains available in the payload;
// missing acquisition material cannot fall back to a shared project root.
type workspaceGateRunner struct {
	recovery  error
	runner    executor.GateRunnerIface
	workspace *leaseWorkspaceProvisioner
	input     WorkflowGateInput
	lease     executor.LeaseRef
	managed   bool
}

func (r workspaceGateRunner) RunGates(ctx context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	if r.recovery != nil {
		return nil, r.recovery
	}
	// A known managed mode cannot silently choose the standalone adapter.
	if r.workspace == nil {
		return nil, &executor.WorkspaceResultRecoveryError{Err: errors.New("managed gate workspace wrapper is missing")}
	}
	r.workspace.mu.Lock()
	ws := r.workspace.workspace
	root := ""
	if ws != nil {
		root = ws.RootDir
	}
	r.workspace.mu.Unlock()
	snapshot, err := executor.CaptureWorkspaceGateSnapshot(ctx, ws, r.lease, r.managed)
	if err != nil {
		return nil, err
	}
	if root == "" {
		return nil, errors.New("gate evidence requires the provisioned workspace root")
	}
	input := r.input
	input.Root = root
	input.Artifact = output.Data
	input.WorkspaceManaged, input.WorkspaceSnapshot = r.managed, snapshot
	output.Data = input
	return r.runner.RunGates(ctx, names, output)
}

func (w *WorkerLoop) runtimeGateRunner(lease *executor.TaskLease) executor.GateRunnerIface {
	return newRuntimeGateRunner(lease, w.gateRunner, w.leaseWorkspace, w.workflowRunner)
}

func newRuntimeGateRunner(lease *executor.TaskLease, runner executor.GateRunnerIface, workspace *leaseWorkspaceProvisioner, workflow *WorkflowRunner) executor.GateRunnerIface {
	// A scoped lease workspace proves managed acquisition even without the input builder.
	if workspace != nil && workflow == nil {
		return workspaceGateRunner{recovery: &executor.WorkspaceResultRecoveryError{Err: errors.New("managed gate input requires workflow runner")}}
	}
	managed := workflow != nil && workflow.managedWorkspace
	// Managed mode is captured before lease wrappers; absence is recovery, not fallback.
	if runner == nil || (workspace == nil && !managed) {
		return runner
	}
	// Wrapping binds evidence to the admitted lease; without one there is nothing to bind.
	if lease == nil {
		return workspaceGateRunner{recovery: &executor.WorkspaceResultRecoveryError{Err: errors.New("managed gate input requires the admitted lease")}}
	}
	base := workspaceGateRunner{runner: runner, workspace: workspace,
		input: workflow.buildWorkflowGateInput(lease, ""), managed: managed,
		lease: executor.ProvisionOptsFromLease(*lease).Lease}
	if observer, ok := runner.(GatePromptCapabilityObserver); ok {
		return workspacePromptGateRunner{base, observer}
	}
	return base
}

type workspacePromptGateRunner struct {
	workspaceGateRunner
	observer GatePromptCapabilityObserver
}

func (r workspacePromptGateRunner) ObserveGatePromptCapabilities(ctx context.Context, names []string) (map[string][]string, func(context.Context) error, error) {
	if r.recovery != nil {
		return nil, nil, r.recovery
	}
	return r.observer.ObserveGatePromptCapabilities(ctx, names)
}

// checkpointGateInput binds restored evidence to the checkpoint's current
// workspace, including after rehydration. A historical text artifact is never
// interpreted as a filesystem root.
func checkpointGateInput(cp *executor.GateCheckpoint) (WorkflowGateInput, error) {
	if cp == nil || cp.WorkspacePath == "" {
		return WorkflowGateInput{}, errors.New("resumed gate evidence requires its checkpoint workspace root")
	}
	data := resumeGateData(cp)
	input, ok := data.(WorkflowGateInput)
	if !ok {
		input = WorkflowGateInput{Artifact: data}
	}
	input.Root = cp.WorkspacePath
	if input.TaskID == "" {
		input.TaskID = cp.TaskID
	}
	return input, nil
}
