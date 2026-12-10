package worker

import (
	"context"
	"errors"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

// RunExecutionCapabilities are isolated attachments for one captured acquisition.
type RunExecutionCapabilities struct {
	ProcessObserver          execproc.ProcessObserver
	RunStates                executor.RunStateStore
	Artifacts                executor.ArtifactHooks
	StageIdentityResolver    StageIdentityResolver
	ExecutionSettingsVersion int
}
type RunCapabilityFactory func(context.Context, executor.TaskLease) (RunExecutionCapabilities, error)

// SetRunCapabilityFactory must be called before starting the loop.
func (w *WorkerLoop) SetRunCapabilityFactory(f RunCapabilityFactory) { w.capabilityFactory = f }

func (r *RunOnceExecutor) attachRunCapabilities(ctx context.Context, lease executor.TaskLease) error {
	factory := r.config.CapabilityFactory
	if factory == nil {
		return nil
	}
	if r.config.ProcessObserver != nil || r.config.RunStates != nil || r.config.Artifacts != nil || r.config.StageIdentityResolver != nil || r.config.ExecutionSettingsVersion != 0 {
		return errors.New("conflicting direct and per-acquisition execution capabilities")
	}
	c, err := factory(ctx, lease)
	if err != nil {
		return err
	}
	if c.ProcessObserver != nil && execproc.HasProcessObserver(ctx) {
		return errors.New("conflicting contextual and per-acquisition process observers")
	}
	mode, err := executionAdmission(lease, c.ExecutionSettingsVersion, r.config.PlacementExecutionProfile)
	if err != nil {
		return err
	}
	if mode != executor.ExecutionLegacy && lease.Workflow != nil && c.RunStates == nil {
		return &executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: lease.Run.Placement, Capability: "run_state_v1"}
	}
	r.config.ProcessObserver = c.ProcessObserver
	r.config.RunStates = c.RunStates
	r.config.Artifacts = c.Artifacts
	r.config.StageIdentityResolver = c.StageIdentityResolver
	r.config.ExecutionSettingsVersion = c.ExecutionSettingsVersion
	return nil
}
