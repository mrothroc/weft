package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// escalateForHumanReview is the single escalation primitive shared by every
// gate-rejection escalation path (human-decision violations, weak-engine/omega, gate
// timeout, budget exhaustion). It dehydrates the workspace and emits exactly
// one EscalationEvent to the reporter; it never calls reporter.Fail (Fail is
// terminal and would conflict with the escalation status).
//
// Escalation displays the acquisition's admitted reruns, not evaluation attempts.
func (w *WorkflowRunner) escalateForHumanReview(
	ctx context.Context,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	state string,
	handler string,
	reason string,
	question string,
	options []string,
	metadata map[string]string,
	cause ...error,
) error {
	event, err := w.buildHumanReviewEvent(ctx, lease, workspace, state, handler, reason, question, options, metadata)
	if err != nil {
		return err
	}
	return w.submitHumanReviewEvent(ctx, event, "workflow escalated", cause...)
}

func (w *WorkflowRunner) buildHumanReviewEvent(
	ctx context.Context,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	state string,
	handler string,
	reason string,
	question string,
	options []string,
	metadata map[string]string,
) (executor.EscalationEvent, error) {
	if err := executor.NotifyWorkspaceDisposition(ctx, w.provisioner, workspace, executor.WorktreeRecoveryUnsettled); err != nil {
		return executor.EscalationEvent{}, err
	}
	if metadata == nil {
		metadata = buildStateEscalationMetadata(state, handler, workspace)
	}
	// Every worker-created escalation records the engine and model of the run it
	// escalated, so a redispatch can put that pair back on the lease instead of
	// enqueuing a row with an empty required engine. Callers never set these
	// keys themselves; the lease is the single source.
	delete(metadata, "model")
	for k, v := range executor.EngineModelMetadata(lease.RequiredEngine, lease.Contract.Model) {
		metadata[k] = v
	}

	var dehydration *executor.DehydrationPayload
	if w.dehydrator != nil {
		payload, dehydrateErr := w.dehydrator.Dehydrate(ctx, workspace, executor.DehydrationContext{
			ProcessState:  state,
			Model:         lease.Contract.Model,
			RevisionCount: w.revisionBudget.Used(),
			GateHistory:   nil,
			ImageDigest:   executor.ImageDigestFromEnv(),
		})
		if dehydrateErr != nil {
			return executor.EscalationEvent{}, fmt.Errorf("dehydrate workspace for task %s at state %s: %w", lease.TaskID, state, dehydrateErr)
		}
		dehydration = payload
		slog.Info("workspace dehydrated",
			"task_id", lease.TaskID,
			"state", state,
			"patch_bytes", len(payload.WorkspacePatch),
			"image_digest", payload.ImageDigest,
		)
	}

	return executor.EscalationEvent{
		TaskID:         lease.TaskID,
		Reason:         reason,
		RevisionCount:  w.revisionBudget.Used(),
		RevisionBudget: lease.Contract.RevisionBudget,
		TaskSpec:       lease.TaskSpec,
		Question:       question,
		Options:        append([]string{}, options...),
		Metadata:       metadata,
		Dehydration:    dehydration,
	}, nil
}

func (w *WorkflowRunner) submitHumanReviewEvent(ctx context.Context, event executor.EscalationEvent, classification string, causes ...error) error {
	return w.submitHumanReviewFinalization(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event}}, classification, causes...)
}
func (w *WorkflowRunner) submitHumanReviewFinalization(ctx context.Context, request executor.Finalization, classification string, causes ...error) error {
	result := error(&executor.HandledRunError{Reason: classification})
	for _, cause := range causes {
		if cause != nil {
			result = errors.Join(result, cause)
		}
	}
	request.AcceptedResult = result
	return w.finalizer.Finalize(ctx, request)
}

// buildViolationEscalationPrompt delegates to the plugin-supplied policy
// provider to extract the human-facing question and options. When the
// provider returns ("", nil) the runner falls back to its canned wording.
func buildViolationEscalationPrompt(policy RetryPolicyProvider, gateName string, violations []gate.Violation, annotations []any, fallback string) (string, []string) {
	if policy == nil {
		policy = defaultRetryPolicyProvider{}
	}
	question, options := policy.EscalationPrompt(gateName, violations, annotations, fallback)
	if question == "" {
		question = fallback
	}
	if len(options) == 0 {
		options = []string{
			"Provide the preferred approach and resume",
			"Request another revision with specific guidance",
			"Cancel or re-scope the task",
		}
	}
	return question, options
}

type workStageAttemptState struct {
	artifactRewrite   bool
	siblingGuidance   string
	lastFindings      []gate.Violation
	findingRefs       []string
	lastAnnotations   []any
	lastOutput        *gate.StageOutput
	lastGateName      string
	gateFrom, gateTo  string
	evaluationAttempt int
}

type gateSequenceResult struct {
	preserveWorkspace bool
	allPassed         bool
	rejectedGate      string
	allViolations     []gate.Violation
	allAnnotations    []any
	terminal          bool
}
