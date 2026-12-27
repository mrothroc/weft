package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/internal/boundedtext"
	"wefthq.dev/weft/core/process"
)

type artifactAttempt struct {
	hooks          executor.ArtifactHooks
	files          *executor.ArtifactFiles
	request        executor.ArtifactRequest
	expected       string
	publishedFiles []executor.ArtifactFile
}

func prepareArtifactAttempt(ctx context.Context, h executor.ArtifactHooks, root string, s process.State, b executor.ArtifactBinding, inputs ...executor.ArtifactInput) (*artifactAttempt, error) {
	if !executor.ArtifactHooksAvailable(h) {
		return nil, executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil)
	}
	if err := h.Contract(ctx); err != nil {
		var typed *executor.ArtifactError
		if errors.As(err, &typed) {
			return nil, err
		}
		return nil, executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", err)
	}
	if err := process.ValidateArtifacts(s); err != nil {
		return nil, executor.ArtifactFailure("ARTIFACT_DECLARATION_INVALID", err)
	}
	if b.Actor == "" || b.RunID == "" || b.Attempt == 0 || b.Generation == "" || b.TaskRef == "" || b.WorkflowDigest == "" || b.Stage == "" || b.Visit == 0 {
		return nil, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
	}
	r := executor.ArtifactRequest{Version: 1, Phase: "prepare", Hook: *s.ArtifactHook, Binding: b, Outputs: s.Outputs, Inputs: inputs}
	if len(inputs) == 1 {
		r.StoredRef = inputs[0].StoredRef
		r.ExpectedRevision = inputs[0].Revision
	}
	executor.SealArtifactRequest(&r)
	ack, err := invokeArtifactHook(ctx, h, r)
	if err != nil {
		return nil, err
	}
	files, err := executor.PrepareArtifactFiles(root, s.Outputs)
	if err != nil {
		return nil, err
	}
	return &artifactAttempt{hooks: h, files: files, request: r, expected: ack.Revision}, nil
}
func invokeArtifactHook(ctx context.Context, h executor.ArtifactHooks, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if err := ctx.Err(); err != nil {
		return executor.ArtifactAck{}, err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return executor.ArtifactAck{}, err
	}
	if len(raw) > executor.MaxArtifactWireBytes {
		return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	ack, err := h.Invoke(ctx, r)
	if err != nil {
		var typed *executor.ArtifactError
		var recovery *executor.ArtifactRecoveryError
		if errors.As(err, &typed) || errors.As(err, &recovery) {
			return ack, err
		}
		return ack, executor.ArtifactFailure("ARTIFACT_HOOK_FAILED", err)
	}
	if err := ctx.Err(); err != nil {
		return ack, &executor.ArtifactRecoveryError{Err: err, OperationKey: r.OperationKey, Receipt: &ack}
	}
	if err := executor.ValidateArtifactAck(r, ack); err != nil {
		return ack, &executor.ArtifactRecoveryError{Err: err, OperationKey: r.OperationKey, Receipt: &ack}
	}
	return ack, nil
}
func (a *artifactAttempt) publish(ctx context.Context) (executor.ArtifactAck, error) {
	files, err := a.files.Collect()
	if err != nil {
		return executor.ArtifactAck{}, err
	}
	r := a.request
	r.Phase = "publish"
	r.Files = files
	r.ExpectedRevision = a.expected
	executor.SealArtifactRequest(&r)
	a.request = r
	// Keep the collected paths and digests independent of the hook's request slice.
	published := slices.Clone(files)
	ack, err := invokeArtifactHook(ctx, a.hooks, r)
	if err == nil {
		a.publishedFiles = published
	}
	return ack, err
}
func (w *WorkflowRunner) artifactBinding(ctx context.Context, lease *executor.TaskLease, name string, visit uint64) (executor.ArtifactBinding, error) {
	if w.runStates == nil || w.stageBaseline == nil {
		return executor.ArtifactBinding{}, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
	}
	c, err := w.runStates.ExecutionContext(ctx)
	if err != nil {
		return executor.ArtifactBinding{}, err
	}
	if !c.Run.Equal(w.stageBaseline.Run) || c.ExecutionID != lease.ExecutionID || c.Subject.TaskRef != lease.TaskID || c.AuthorRef == "" {
		return executor.ArtifactBinding{}, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
	}
	actor := executor.FreshLaunchPrincipal(ctx)
	native := lease.StageExecution != nil && lease.StageExecution.Session != nil
	if native {
		actor = lease.StageExecution.Session.Principal
	}
	if !native && actor == "" {
		actor = c.AuthorRef
	} else {
		record, e := w.runStates.Load(ctx, c.Run.RunID)
		if e != nil || visit == 0 || visit > uint64(len(record.StageVisits)) || record.StageVisits[visit-1].ActorRef != actor {
			return executor.ArtifactBinding{}, executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", e)
		}
	}
	return executor.ArtifactBinding{RunID: c.Run.RunID, Attempt: c.Run.Attempt, Generation: c.Run.Lease.Generation, TaskRef: c.Subject.TaskRef, Actor: actor, WorkflowDigest: c.Workflow.SHA256, Stage: name, Visit: visit}, nil
}

// executionMode is the admitted mode of this run: staged once the runner has
// captured a stage baseline, legacy otherwise.
func (w *WorkflowRunner) executionMode() executor.ExecutionMode {
	if w.stageBaseline != nil {
		return executor.ExecutionStaged
	}
	return executor.ExecutionLegacy
}

// preflightArtifacts checks the hook for stages the run cannot avoid, in either
// placement; unreachable declarations demand nothing and optional stages are
// checked again at entry.
func (w *WorkflowRunner) preflightArtifacts(ctx context.Context, def *process.ProcessDefinition, start, end string) error {
	stages, err := executor.RequiredAdmissionStages(def, start, end)
	if err != nil {
		return err
	}
	for _, state := range stages {
		if executor.ArtifactHookRequired(state) {
			return w.checkArtifactStageRequirements(ctx, state)
		}
	}
	return nil
}

func (w *WorkflowRunner) checkArtifactStageRequirements(ctx context.Context, state process.State) error {
	if !executor.ArtifactHookRequired(state) {
		return nil
	}
	if !executor.ArtifactPlatformSupported {
		return executor.ArtifactFailure("ARTIFACT_PLATFORM_UNSUPPORTED", nil)
	}
	if !executor.ArtifactHooksAvailable(w.artifactHooks) {
		return executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil)
	}
	err := w.artifactHooks.Contract(ctx)
	var typed *executor.ArtifactError
	if err != nil && !errors.As(err, &typed) {
		return executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", err)
	}
	return err
}

// Both gated and ungated work consume acknowledged review feedback through the
// same lease-wide revision budget. Publication is completed before another visit.
func (w *WorkflowRunner) executeArtifactWorkAttempt(ctx context.Context, engine executor.RuntimeEngine, lease *executor.TaskLease, ws *executor.Workspace, def *process.ProcessDefinition, name, gateFrom string, attempt int) (gate.StageOutput, error) {
	for {
		out, err := w.executeWorkAttempt(ctx, engine, lease, ws, def, name, gateFrom, attempt)
		if err != nil {
			return out, err
		}
		if w.pendingRevision != nil && w.pendingRevision.artifactRewrite {
			attempt++
			continue
		}
		data, ok := out.Data.(executor.ArtifactStageOutput)
		if !ok || data.Receipt.Review != "revision_required" {
			return out, nil
		}
		findings := []gate.Violation{}
		if data.Receipt.Findings != nil {
			for _, f := range data.Receipt.Findings {
				findings = append(findings, gate.Violation{Description: f.Message, Severity: f.Severity, Type: f.Category})
			}
		} else {
			for _, f := range data.Receipt.Feedback {
				findings = append(findings, gate.Violation{Description: f})
			}
		}
		if len(findings) == 0 {
			findings = append(findings, gate.Violation{Description: "Revise the declared artifacts"})
		}
		target := name
		routed := data.Receipt.NextState != ""
		if routed {
			target = data.Receipt.NextState
			if !process.NewStateMachine(def).IsLegalTransition(name, target) {
				return out, executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
			}
			if err := w.checkRangeEntry(ctx, lease, ws, def, name, target); err != nil {
				return out, err
			}
		}
		if settings := def.States[name].Execution; settings != nil && settings.MaxRevisionRounds > 0 {
			if err := w.checkArtifactRevisionRounds(ctx, lease, ws, def, name, settings.MaxRevisionRounds, data); err != nil {
				return out, err
			}
		}
		if !routed && !w.revisionBudget.CanRerun() {
			return gate.StageOutput{}, w.handleBudgetExhaustion(ctx, lease, ws, def, name, name, name, "artifact_hook", attempt+1, findings)
		}
		copy := out
		w.pendingRevision = &workStageAttemptState{rejectedFindings: findings, lastFindings: findings, lastGateName: "artifact_hook", lastOutput: &copy, gateFrom: name, gateTo: target, evaluationAttempt: attempt + 1}
		if routed {
			return out, nil
		}
		attempt++
	}
}

// A refusal settles the engine visit without supplying a publication receipt.
type artifactRefusal struct {
	Binding      executor.ArtifactBinding `json:"binding"`
	OperationKey string                   `json:"operation_key"`
	InputDigest  string                   `json:"input_digest"`
	Reason       string                   `json:"reason"`
}

func (w *WorkflowRunner) refusedPublication(ctx context.Context, lease *executor.TaskLease, ws *executor.Workspace, state process.State, attempt int, pending *workStageAttemptState, r executor.ArtifactRequest, cause error) error {
	var recovery *executor.ArtifactRecoveryError
	if errors.As(cause, &recovery) || r.Phase != "publish" {
		return w.artifactStageError(ctx, lease, ws, state.Name, cause)
	}
	// A hook can review during publication even without a separate reviewer stage.
	var failure *executor.ArtifactError
	if lease.Run.Placement == "adhoc" && errors.As(cause, &failure) && failure.Reason == "ARTIFACT_HOOK_FAILED" {
		if request, ok := failure.Err.(*executor.ArtifactReviewRequest); ok && request != nil {
			if err := w.finalizer.Check(ctx, cause); err != nil {
				return err
			}
			metadata := workEscalationMetadata(state.Name, state.Name, "artifact_hook", ws)
			metadata["review_session_id"] = request.SessionID
			return w.escalateForHumanReview(ctx, lease, ws, state.Name, "artifact_hook", executor.EscalationReasonHumanReviewRequest, request.Question, request.Options, metadata)
		}
	}
	var refusal *executor.ArtifactVerdictRefusal
	if !errors.As(cause, &refusal) ||
		state.Execution == nil || state.Execution.IndependentOf == "" || len(r.Inputs) != 1 ||
		r.Inputs[0].Binding.Stage != state.Execution.IndependentOf || len(r.Files) != 1 {
		return w.artifactStageError(ctx, lease, ws, state.Name, cause)
	}
	if err := w.finalizer.Check(ctx, cause); err != nil {
		return err
	}
	if pending != nil && pending.artifactRewrite {
		const reason = "ARTIFACT_VERDICT_REWRITE_EXHAUSTED"
		input := r.Inputs[0]
		metadata := buildStateEscalationMetadata(state.Name, "artifact_hook", ws)
		metadata["reason"], metadata["artifact_ref"], metadata["artifact_revision"] = reason, input.StoredRef, input.Revision
		question, _ := boundedtext.Normalize(fmt.Sprintf("Invalid verdict after one rewrite at %s. Inspect the retained output. %s", state.Name, executor.SanitizeFinding(ctx, refusal.Message)), 512)
		return w.escalateForHumanReview(ctx, lease, ws, state.Name, "artifact_hook", reason, question, nil, metadata)
	}
	if !refusal.Rewrite {
		return cause
	}
	evidence := artifactRefusal{Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest, Reason: "ARTIFACT_VERDICT_INVALID"}
	out := gate.StageOutput{Stage: state.Name, Data: map[string]artifactRefusal{"artifact_refusal": evidence}}
	if err := w.completeStage(ctx, r.Binding.Visit, out); err != nil {
		return err
	}
	w.pendingRevision = &workStageAttemptState{
		artifactRewrite: true, lastGateName: "artifact_hook", gateFrom: state.Name, gateTo: state.Name,
		evaluationAttempt: attempt + 1, lastFindings: []gate.Violation{{Description: refusal.Message}},
		lastOutput: &gate.StageOutput{Data: string(r.Files[0].Content)},
	}
	return nil
}

func (w *WorkflowRunner) artifactStageError(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, stage string, cause error) error {
	var failure *executor.ArtifactError
	var recovery *executor.ArtifactRecoveryError
	if errors.As(cause, &recovery) || !errors.As(cause, &failure) || (failure.Reason != "ARTIFACT_HOOK_UNAVAILABLE" && failure.Reason != "ARTIFACT_HOOK_VERSION_UNSUPPORTED" && failure.Reason != "ARTIFACT_STAGE_POLICY_UNAVAILABLE") {
		return cause
	}
	if err := w.finalizer.Check(ctx, cause); err != nil {
		return err
	}
	event, err := w.buildHumanReviewEvent(ctx, lease, workspace, stage, "artifact_hook", failure.Reason, "Supply the required artifact hook before resuming this stage.", nil, nil)
	if err != nil {
		return err
	}
	return w.finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event}, AcceptedResult: errors.Join(&executor.HandledRunError{Reason: failure.Reason}, cause)})
}
