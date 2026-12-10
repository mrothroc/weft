package cliexec

import (
	"context"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/procidentity"
)

// ProcessObservationEvent takes precedence over parsed child output and controls.
// Trusted local evidence survives cancellation independently of public events.
func ProcessObservationEvent(taskID, source string, result execproc.Result) (iexecutor.FailedEvent, bool) {
	failure := executor.ProcessObservationFailure(result.Err)
	if failure == nil {
		return iexecutor.FailedEvent{}, false
	}
	reason := "CLI execution failed; " + failure.Error()
	if result.Class == execproc.Timeout {
		reason = "execution timed out; " + reason
	}
	return iexecutor.FailedEvent{Action: iexecutor.ActionFailed, TaskID: taskID, Err: failure, Reason: reason, AttemptCount: 1, Evidence: BuildEvidence(result, source)}, true
}

// WithExecutionProcessEvidence installs the existing host probe for either
// observation port, preserving an explicitly supplied probe and durable policy.
func WithExecutionProcessEvidence(ctx context.Context) context.Context {
	ctx = procidentity.WithExecutionProbe(ctx)
	if execproc.HasProcessEvidenceCollector(ctx) && !execproc.HasProcessIdentityProbe(ctx) {
		return execproc.WithProcessIdentityProbe(ctx, procidentity.ExecutionProbe{})
	}
	return ctx
}
