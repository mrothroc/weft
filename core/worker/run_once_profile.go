package worker

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func (r *RunOnceExecutor) checkNamedProfileAdmission(binding executor.RunBinding) error {
	profile := r.config.PlacementExecutionProfile
	if !profile.IsNamed() {
		return nil
	}
	caps := profile.Capabilities()
	_, managed := r.config.Provisioner.(executor.LeaseWorkspaceProvisioner)
	var capability string
	switch {
	case !caps.ManagedWorkspace || !managed:
		capability = "managed_workspace"
	case caps.WorkerBindingVersion != 2 || daemonproto.WorkerBindingContractVersion(binding) != 2:
		capability = "worker_binding_v2"
	case caps.DelegatedGatesVersion != 1:
		capability = "delegated_gates_v1"
	default:
		return nil
	}
	return &executor.ExecutionPlacementError{
		Reason: executor.ExecutionContractUnsupported, Placement: binding.Placement, Capability: capability,
	}
}

// Preserve engine-selection outcomes before checking the workspace profile.
// Constructing an engine is not permission to provision or execute it.
func (r *RunOnceExecutor) runWithProfile(ctx context.Context, lease *executor.TaskLease, h *LeaseHandle, authority any, d *runExecutionDeps, expectation string) error {
	ctx = executor.WithPlacementCompletionPolicy(ctx, r.config.PlacementExecutionProfile)
	providerReported := executor.UsesProviderReportedCompletion(ctx)
	if d.workspace != nil || (expectation == "observational" && !providerReported) {
		return r.runBody(ctx, lease, h, authority, d)
	}
	_, err := d.factory(lease.RequiredEngine)
	if executor.IsEngineSelectionError(err) {
		return d.finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: err.Error()}, AcceptedResult: errors.Join(&executor.HandledRunError{Reason: err.Error()}, err)})
	}
	if cancelled := workerCancellationError(ctx, err); cancelled != nil {
		return cancelled
	}
	var refusal *executor.TerminalReportError
	if errors.As(err, &refusal) {
		return err
	}
	if providerReported {
		return &executor.ExternalEffectProfileError{Reason: "provider-reported completion requires a managed workspace provider"}
	}
	return &executor.ExternalEffectProfileError{Reason: "named result requires a managed workspace provider"}
}
