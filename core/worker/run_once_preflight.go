package worker

import (
	"context"
	"errors"
	"slices"

	"wefthq.dev/weft/core/executor"
)

func (r *RunOnceExecutor) preflightEvidenceVersions(ctx context.Context, lease *executor.TaskLease, workflow *WorkflowRunner) (map[string][]int, error) {
	configured := r.config.CompletionEvidenceVersions
	versions := make(map[string][]int)
	mode, err := executionAdmission(*lease, r.config.ExecutionSettingsVersion, r.config.PlacementExecutionProfile)
	if err != nil {
		return nil, err
	}
	if lease.Workflow == nil || mode == executor.ExecutionLegacy {
		versions[lease.RequiredEngine] = slices.Clone(configured[lease.RequiredEngine])
		return versions, nil
	}
	if lease.Workflow.ProcessYAML == "" {
		return nil, errors.New("completion preflight requires a frozen workflow definition")
	}
	def, err := resolveProcessDefinition(ctx, "", lease.Workflow)
	if err != nil {
		return nil, err
	}
	stages, err := ExecutableStages(*lease.Workflow, def, r.config.PlacementExecutionProfile, lease.Contract, workflow.rangePlan)
	if err != nil {
		return nil, err
	}
	for _, stage := range stages {
		selected := lease.RequiredEngine
		if stage.Execution != nil && stage.Execution.Engine != "" {
			selected = stage.Execution.Engine
		}
		if _, present := versions[selected]; !present {
			versions[selected] = slices.Clone(configured[selected])
		}
	}
	return versions, nil
}

// Publish only acquisition identity and cancellation to the policy check.
// In particular, the run event session in the execution context is an effect port.
type runPreflightContext struct{ context.Context }

func (runPreflightContext) Value(any) any { return nil }

func (r *RunOnceExecutor) runPreflight(ctx context.Context, binding executor.LeaseBinding, finalizer *executor.RunFinalizer, versions map[string][]int) error {
	if r.config.Preflight == nil && !r.config.RequireExecutionEvidenceV1 {
		return nil
	}
	ctx = finalizer.Context(ctx)
	if err := finalizer.Check(ctx, nil); err != nil {
		return finalizer.FinishRun(ctx, err)
	}
	var failure RunPreflightFailure
	// V1 has a single report-level engine. Each map key is an effective
	// executable-stage engine, including those that lack version support.
	if r.config.RequireExecutionEvidenceV1 && len(versions) > 1 {
		failure = PreflightEvidenceMixedEngines
	} else if r.config.Preflight != nil {
		failure = r.config.Preflight(executor.WithLeaseBinding(runPreflightContext{ctx}, binding), versions)
	}
	if err := finalizer.Check(ctx, nil); err != nil {
		return finalizer.FinishRun(ctx, err)
	}
	if failure == "" {
		return nil
	}
	// Only closed reason codes can cross the reporting boundary.
	switch failure {
	case PreflightEvidencePolicyIncompatible, PreflightEvidenceVersionIncompatible, PreflightEvidenceMixedEngines:
	default:
		failure = PreflightEvidencePolicyIncompatible
	}
	reason := failure.Error()
	return finalizer.Finalize(ctx, executor.Finalization{
		Payload:        executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason},
		Diagnostic:     &executor.FailureDiagnostic{Reason: reason},
		AcceptedResult: errors.Join(&executor.HandledRunError{Reason: reason}, failure),
	})
}
