package runcomposition

import (
	"context"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/taskcoord"
)

// PoolCapabilityFactory builds lazy, immutable ports for a captured acquisition.
// It negotiates the serving provider before any workspace or engine effects.
func (c Capabilities) PoolCapabilityFactory(call PoolCall) worker.RunCapabilityFactory {
	return func(ctx context.Context, lease executor.TaskLease) (worker.RunExecutionCapabilities, error) {
		result := worker.RunExecutionCapabilities{}
		if c.ProcessObserverFactory != nil {
			binding, ok := executor.LeaseBindingFromContext(ctx)
			if !ok || !binding.Run.Equal(lease.Run) || binding.ExecutionID != lease.ExecutionID || binding.TaskID != lease.TaskID || binding.Lease != lease.Run.Lease {
				return result, executor.ErrContinuityBindingMismatch
			}
			observer, err := c.ProcessObserverFactory(ctx, binding)
			if err != nil {
				return result, err
			}
			if observer == nil {
				return result, errors.New("required process observer unavailable")
			}
			result.ProcessObserver = observer
		}
		mode, err := executor.CheckLeaseExecution(lease)
		if err != nil || mode == executor.ExecutionLegacy {
			return result, err
		}
		b, ok := executor.LeaseBindingFromContext(ctx)
		if !ok || !b.Run.Equal(lease.Run) || b.ExecutionID != lease.ExecutionID || b.TaskID != lease.TaskID || b.Lease != lease.Run.Lease {
			return result, executor.ErrContinuityBindingMismatch
		}
		if call == nil {
			return result, errors.New("pool execution provider unavailable")
		}
		probe := public.StageOverrideProbe(lease.Workflow)
		if probe == nil {
			probe = json.RawMessage(`{}`)
		}
		raw, err := call(ctx, daemonproto.MethodRunContract, probe)
		if err != nil {
			return result, err
		}
		contract, err := daemonproto.DecodeRunContractResult(raw)
		if err != nil {
			return result, err
		}
		if lease.Workflow.HasStageOverrides() && contract.StageOverridesVersion != 1 {
			return result, &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: "pool", Capability: "stage_overrides_v1"}
		}
		if contract.ExecutionSettingsVersion != executor.ExecutionSettingsVersion {
			return result, &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: "pool", Capability: "execution_settings_v1"}
		}
		result.ExecutionSettingsVersion = contract.ExecutionSettingsVersion
		if lease.Workflow == nil {
			return result, nil
		}
		if contract.RunStateVersion != 1 {
			return result, &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: "pool", Capability: "run_state_v1"}
		}
		state := NewPoolRunStateStore(call, b)
		check := func(ctx context.Context) error {
			current, ok := executor.LeaseBindingFromContext(ctx)
			if !ok || !current.Equal(b) {
				return executor.ErrContinuityBindingMismatch
			}
			return ctx.Err()
		}
		resolver := NewStageHeadResolver(state, check)
		result.RunStates = state
		result.StageIdentityResolver = resolver
		if contract.PoolArtifactHooksVersion == 1 && declaresOutputs(lease.Workflow) {
			// The executing author is the provider's authenticated context; the
			// hook policy, contract and reviewer authorization match ad hoc.
			context, err := state.ExecutionContext(ctx)
			if err != nil {
				return result, err
			}
			hooks := taskcoord.ArtifactHooks{Transport: &poolArtifactTransport{call: call, binding: b, author: context.AuthorRef, state: state}, Declared: c.ArtifactContract}
			hooks.Policy = c.BindArtifactStagePolicy(hooks, check)
			result.Artifacts = hooks
		}
		return result, nil
	}
}

func PoolCallFromRouter(router DaemonRouter) PoolCall {
	return func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
		var raw json.RawMessage
		err := routeWithContext(ctx, router, method, p, &raw)
		return raw, err
	}
}

func declaresOutputs(workflow *executor.WorkflowSpec) bool {
	def, err := process.ParseProcessYAML([]byte(workflow.ProcessYAML))
	if err != nil {
		return false
	}
	for _, state := range def.States {
		if len(state.Outputs) > 0 {
			return true
		}
	}
	return false
}
