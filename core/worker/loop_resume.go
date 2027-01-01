package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// resumePendingCheckpoints resumes valid rows and prunes unusable rows before
// polling. Run admission refusals retain evidence and stop startup before polling.
// Other refusals continue enumeration unless the optional embedder hook returns
// an error. A list failure stops startup: a worker that cannot see its retained
// checkpoints cannot know what it would redispatch over.
func (w *WorkerLoop) resumePendingCheckpoints(ctx context.Context) error {
	if w.checkpointStore == nil {
		return nil
	}
	checkpoints, err := w.checkpointStore.ListCheckpoints(ctx)
	if err != nil {
		slog.Error("failed to list checkpoints on startup, stopping before polling", "error", err)
		return fmt.Errorf("list retained checkpoints on startup: %w", err)
	}
	for i := range checkpoints {
		if ctx.Err() != nil {
			return nil
		}
		cp := &checkpoints[i]
		if err := w.processCheckpoint(ctx, cp); err != nil {
			var admission *RunAdmissionError
			if errors.As(err, &admission) {
				return err
			}
			if hookErr := w.observeTerminalReport(cp.TaskID, err); hookErr != nil {
				return hookErr
			}
		}
	}
	return nil
}

// processCheckpoint handles a single checkpoint: it binds the saved
// acquisition, then either resumes gate evaluation or escalates and clears it.
// Nothing is reported or deleted for a checkpoint whose acquisition cannot be
// bound; such a row is retained and startup stops (RunAdmissionError).
func (w *WorkerLoop) processCheckpoint(ctx context.Context, cp *executor.GateCheckpoint) error {
	taskID := cp.TaskID
	leaseToken := cp.LeaseToken

	// An outstanding dispute guard is retained for inspection: the dispute
	// adjudication audit has not been acknowledged, so settling from saved
	// gate results would bypass the disputed objection and its evidence.
	if cp.DisputeGuard != nil {
		slog.Error("checkpoint retained for inspection", "task_id", taskID, "reason", "dispute_guard_pending",
			"gate", cp.DisputeGuard.GateName, "evaluation_id", cp.DisputeGuard.SourceEvaluationID)
		return &executor.RunStateRecoveryError{Err: errors.New("workflow checkpoint retains an unacknowledged gate dispute guard")}
	}
	if automaticCheckpointHeld(cp) {
		return &executor.RunStateRecoveryError{Err: errors.New("automatic gate checkpoint awaiting adjudication or terminal delivery")}
	}
	if _, bound := ctx.Value(leaseHandleKey{}).(*LeaseHandle); !bound {
		if taskID == "" || leaseToken == "" || cp.ExecutionID == "" || cp.LeaseGeneration == "" {
			return &RunAdmissionError{Cause: fmt.Errorf("%w: checkpoint lacks complete acquisition identity", executor.ErrInvalidRunBinding)}
		}
		binding := executor.LeaseBinding{TaskID: taskID, ExecutionID: cp.ExecutionID, Lease: executor.LeaseRef{Token: leaseToken, Generation: cp.LeaseGeneration}}
		run, err := w.resolveSavedRun(ctx, binding)
		if err != nil {
			// A retained blocked checkpoint can outlive its grant, which may
			// have ended by expiry before any escalation was delivered. The
			// block held on queue authority is what guarantees a human sees
			// it, so the row is left in place without stopping startup. A
			// coordinator that lists only held acquisitions never returns
			// such a row; a local store does. Any other unbindable row still
			// stops startup.
			if held, ok := firstInvocationBlock(cp); ok {
				slog.Error("retained blocked checkpoint has no live grant; leaving it for a human",
					"task_id", taskID, "run_id", held.ExplicitRunID, "invocation_id", held.InvocationID,
					"gate", held.GateName, "error", err)
				return nil
			}
			return err
		}
		// The captured handle's context inherits the resolved run, which
		// resumed gate invocations are recorded under.
		ctx = context.WithValue(ctx, resumeRunKey{}, run.RunID)
		lease, handle, err := w.captureExecution(ctx, &executor.TaskLease{Run: run, TaskID: taskID, LeaseToken: leaseToken, LeaseGeneration: cp.LeaseGeneration, ExecutionID: cp.ExecutionID}, nil)
		if err != nil {
			return err
		}
		defer w.retireExecution(handle)
		if err := w.startLeaseRenewal(handle, 0, true); err != nil {
			return err
		}
		copy := *cp
		copy.ExecutionID = lease.ExecutionID
		return w.executionLoop(handle).processCheckpoint(handle.Context(), &copy)
	}

	// 1. A refusal held for this run is the human-facing fact. It precedes
	// expiry, any prune and any gate, and the row is retained either way.
	runID, _ := ctx.Value(resumeRunKey{}).(string)
	if held, ok := heldInvocationBlock(cp, runID); ok {
		slog.Warn("checkpoint holds a blocked gate invocation, escalating and retaining it",
			"task_id", taskID, "gate", held.GateName, "invocation_id", held.InvocationID)
		return w.escalateBlockedCheckpoint(ctx, cp)
	}
	// The configured provider and original path are needed before gate replay,
	// expiry pruning or rehydration can act on the retained material.
	if err := executor.CheckTmpdirCheckpointRecovery(w.checkpointProvisioner, cp.WorkspacePath); err != nil {
		slog.Error("checkpoint retained for inspection", "task_id", taskID, "error", err)
		return err
	}

	// Effects are checked before any prune, expiry or rehydration can erase
	// their uncertainty. Without an absolute workspace path there is no location
	// for the evidence: the check is skipped and the required-field check below
	// classifies the row as corrupt, instead of resolving the path against the
	// worker's working directory. This loop is lease-scoped: its provisioner is
	// the lease guard, never itself a LeaseWorkspaceProvisioner, and
	// leaseWorkspace is set exactly when the configured provisioner is managed.
	usableWorkspacePath := filepath.IsAbs(cp.WorkspacePath)
	if usableWorkspacePath {
		if err := executor.CheckCheckpointExternalEffects(ctx, cp, w.leaseWorkspace != nil); err != nil {
			return err
		}
		if settled, err := w.settleFleetCheckpoint(ctx, cp, cp.PassedGates); settled || err != nil {
			return err
		}
	}

	// 2. Validate required fields before expiry: zero expiry is corruption.
	// Acquisition identity was validated before binding; resume needs to know which
	// gates to run. Checkpoints written without GateNames (including any
	// persisted by RunnerRuntime builds that predate populating them from the
	// task contract) stay rejected here: the checkpoint does not record the
	// task contract, so the gate set cannot be reconstructed safely, and
	// resuming with a guessed set could silently skip gates. Rejection
	// escalates to a human and then deletes the checkpoint — the same outcome
	// those checkpoints always had — and the checkpoint TTL bounds how long
	// such legacy entries can persist.
	if cp.ExpiresAt.IsZero() || !usableWorkspacePath || len(cp.GateNames) == 0 {
		slog.Error("CRITICAL: corrupted checkpoint, deleting and escalating",
			"task_id", taskID,
			"has_expiry", !cp.ExpiresAt.IsZero(),
			"has_workspace_path", cp.WorkspacePath != "",
			"workspace_path_absolute", usableWorkspacePath,
			"gate_names", len(cp.GateNames))
		return w.pruneCheckpoint(ctx, cp, "CHECKPOINT_CORRUPTED")
	}

	// Check expiry only after required fields establish a usable checkpoint.
	if cp.ExpiresAt.Before(time.Now()) {
		slog.Warn("checkpoint expired, deleting and escalating",
			"task_id", taskID,
			"expired_at", cp.ExpiresAt)
		return w.pruneCheckpoint(ctx, cp, "CHECKPOINT_EXPIRED")
	}

	// 3. Check workspace existence. When the recorded local path is gone
	// (e.g. the worker's filesystem did not survive a restart) but the
	// checkpoint carries a durable workspace URI and a rehydrator is
	// configured, download the workspace from durable storage and resume
	// against the rehydrated path. Otherwise fall back to the
	// WORKSPACE_MISSING escalation.
	if _, err := os.Stat(cp.WorkspacePath); err != nil {
		rehydrated, ok := w.rehydrateMissingWorkspace(ctx, cp, err)
		if !ok {
			return w.deleteAndEscalate(ctx, cp, "WORKSPACE_MISSING")
		}
		// Resume against the rehydrated local path. resumeGateEvaluation
		// reads cp.WorkspacePath, so it must point at the new directory.
		cp.WorkspacePath = rehydrated
	}

	// 4. Resume gate evaluation.
	slog.Info("resuming from checkpoint",
		"task_id", taskID,
		"passed_gates", len(cp.PassedGates),
		"remaining_gates", len(cp.GateNames)-len(cp.PassedGates),
		"retry_count", cp.RetryCount)

	if err := w.resumeGateEvaluation(ctx, cp); err != nil {
		var refusal *executor.TerminalReportError
		var handled *executor.HandledRunError
		var recovery *executor.RunStateRecoveryError
		var resultRecovery *executor.WorkspaceResultRecoveryError
		if errors.As(err, &refusal) || executor.TerminalReportWasUnsubmitted(err) {
			executor.GlobalCheckpointMetrics.ResumeFail.Add(1)
			return err
		}
		if errors.As(err, &recovery) || errors.As(err, &resultRecovery) {
			slog.Error("checkpoint retained for inspection", "task_id", taskID, "error", err)
			return err
		}
		if errors.As(err, &handled) {
			slog.Info("checkpoint resume handled", "task_id", taskID, "error", err)
			if handled.Reason != executor.EscalationReasonGateInvocationBlocked {
				w.cleanupCheckpoint(ctx, taskID)
			}
			return err
		}
		// An interrupted attempt is neither a failed resume nor a refused report.
		if cancelErr := workerCancellationError(ctx, err); cancelErr != nil {
			return cancelErr
		}
		slog.Error("checkpoint resume failed, deleting and escalating",
			"task_id", taskID,
			"error", err)
		executor.GlobalCheckpointMetrics.ResumeFail.Add(1)
		return w.deleteAndEscalate(ctx, cp, "RESUME_FAILED")
	}

	// Accepted completion permits checkpoint cleanup.
	slog.Info("checkpoint resume succeeded", "task_id", taskID)
	executor.GlobalCheckpointMetrics.ResumeOK.Add(1)
	w.cleanupCheckpoint(ctx, taskID)
	return nil
}

// rehydrateMissingWorkspace attempts to restore a checkpoint's workspace from
// durable storage when the local path no longer exists. It returns the
// rehydrated local path and true on success; ("", false) when rehydration is
// not possible (no URI or no rehydrator configured) or when the rehydrator
// fails. The statErr is the original os.Stat failure, logged for context.
func (w *WorkerLoop) rehydrateMissingWorkspace(ctx context.Context, cp *executor.GateCheckpoint, statErr error) (string, bool) {
	if cp.WorkspaceURI == "" || w.workspaceRehydrator == nil {
		slog.Warn("checkpoint workspace missing and not rehydratable, escalating",
			"task_id", cp.TaskID,
			"workspace_path", cp.WorkspacePath,
			"has_workspace_uri", cp.WorkspaceURI != "",
			"has_rehydrator", w.workspaceRehydrator != nil,
			"error", statErr)
		return "", false
	}

	slog.Info("checkpoint workspace missing, attempting rehydrate from durable storage",
		"task_id", cp.TaskID,
		"workspace_path", cp.WorkspacePath,
		"workspace_uri", cp.WorkspaceURI)

	localPath, err := w.workspaceRehydrator.Rehydrate(ctx, cp.WorkspaceURI, cp.TaskID)
	if err != nil {
		slog.Warn("checkpoint workspace rehydrate failed, escalating",
			"task_id", cp.TaskID,
			"workspace_uri", cp.WorkspaceURI,
			"error", err)
		return "", false
	}
	if localPath == "" {
		slog.Warn("checkpoint workspace rehydrate returned empty path, escalating",
			"task_id", cp.TaskID,
			"workspace_uri", cp.WorkspaceURI)
		return "", false
	}

	slog.Info("checkpoint workspace rehydrated, resuming",
		"task_id", cp.TaskID,
		"rehydrated_path", localPath)
	return localPath, true
}

// resumeGateEvaluation re-runs the gate pipeline from where it left off.
// It builds a set of already-settled gate names from the checkpoint, then
// evaluates only the remaining gates against the existing workspace.
func (w *WorkerLoop) resumeGateEvaluation(ctx context.Context, cp *executor.GateCheckpoint) error {
	restored, err := restoreCompletionCheckpoint(cp)
	if err != nil {
		return err
	}
	protected, evaluatedPass := restored.protected, restored.evaluatedPass
	runID, _ := ctx.Value(resumeRunKey{}).(string)
	inputHash := executor.GateInputHash(restored.raw)
	remainingGates := cp.GateNames
	if restored.auto != nil {
		// A rejected or waived binding has no entry in PassedGates.
		remainingGates = remainingGates[len(restored.auto.Prefix):]
	} else {
		passedSet := make(map[string]bool, len(cp.PassedGates))
		for _, gr := range cp.PassedGates {
			if gr.PermitsAdvance() {
				passedSet[gr.GateName] = true
			}
		}
		remainingGates = slices.DeleteFunc(slices.Clone(cp.GateNames), func(name string) bool { return passedSet[name] })
	}

	input, inputErr := checkpointGateInput(cp)
	if _, text := input.Artifact.(string); !text && restored.artifact != nil {
		input.Artifact = restored.artifact
	}
	if text, ok := input.Artifact.(string); ok {
		if _, block := stripDisputeBlock(text); block.present {
			slog.Error("checkpoint retained for inspection", "task_id", cp.TaskID, "reason", "dispute_block_unsettled")
			return &executor.RunStateRecoveryError{Err: errors.New("workflow checkpoint retains an unsettled gate dispute block")}
		}
	}

	if scoper, ok := w.checkpointStore.(executor.InvocationScoper); ok && strings.TrimSpace(scoper.InvocationScope()) != "" {
		verified := true
		if restored.sequence != nil {
			verified = restored.verified(cp, scoper.InvocationScope(), runID)
		} else if len(remainingGates) > 0 {
			verified = resumeInvocationState(cp, remainingGates[0], runID, inputHash) != ""
		}
		if !verified {
			slog.Warn("checkpoint invocation state unrecoverable, escalating", "task_id", cp.TaskID, "run_id", runID)
			if err := w.escalateCheckpoint(ctx, cp, executor.EscalationReasonGateInvocationStateUnrecoverable); err != nil {
				return err
			}
			return &executor.HandledRunError{Reason: executor.EscalationReasonGateInvocationStateUnrecoverable}
		}
	}
	if len(remainingGates) == 0 && restored.auto.rejected() {
		return w.rejectAutomaticPrefix(ctx, cp, restored.auto)
	}
	if len(remainingGates) == 0 {
		return w.settleCheckpointGates(ctx, cp, cp.PassedGates, protected, evaluatedPass)
	}

	// Evaluate remaining gates sequentially against the workspace.
	// Accumulate the full gate-result set (the gates that passed before the
	// checkpoint PLUS the gates evaluated on resume) so the completion
	// payload carries durable evidence for every gate, not just the
	// pre-checkpoint ones.
	if inputErr != nil {
		return inputErr
	}

	completedGateResults := append([]gate.GateResult(nil), cp.PassedGates...)
	// The stored invocations are this run's admitted evaluations: recover
	// them before any new attempt is created.
	invocations := executor.NewGateInvocationLedger(cp.Invocations)
	// Persist the (possibly rehydrated) workspace path before running any gate
	// so a crash during the first resumed gate does not lose the new path and
	// force another full rehydrate. Best-effort: a save failure must not block
	// resume (mirrors saveWorkflowCheckpoint).
	w.saveResumeProgress(ctx, cp, completedGateResults, invocations)

	for _, gn := range remainingGates {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		slog.Info("resuming gate evaluation",
			"task_id", cp.TaskID,
			"gate", gn)

		state := resumeInvocationState(cp, gn, runID, inputHash)
		from, to := state, ""
		dispatchInput := restored.raw
		gateOutput := gate.StageOutput{Data: input}
		if b, ok := restored.sequence[gn]; ok {
			state, from, to = restored.state, b.From, b.To
			dispatchInput = restored.inputs[gn]
			gateOutput.Data = input.forBinding(b.WorkflowGateBinding)
		}
		gateStarted := time.Now().UTC()
		dispatchCtx, dispatch, err := invocations.BeginDispatch(ctx, executor.GateDispatchRequest{
			Store: w.checkpointStore, TaskID: cp.TaskID, RunID: runID, State: state,
			GateNames: []string{gn}, Input: dispatchInput,
			Save: func(ctx context.Context) bool {
				return w.saveResumeProgress(ctx, cp, completedGateResults, invocations)
			},
		})
		var result *gate.RunResult
		if err != nil && restored.auto != nil {
			var held *executor.GateInvocationBlockedError
			if !errors.As(err, &held) {
				return &executor.RunStateRecoveryError{Err: err}
			}
		}
		if err == nil {
			result, err = w.gateRunner.RunGates(dispatchCtx, []string{gn}, gateOutput)
			err = dispatch.Finish(dispatchCtx, err)
		}
		executor.RecordGateStepTiming(ctx, gn, from, to, cp.RetryCount+1, gateStarted, time.Now().UTC())
		var blocked *executor.GateInvocationBlockedError
		if errors.As(err, &blocked) {
			slog.Warn("resumed gate invocation blocked, escalating and retaining the checkpoint",
				"task_id", cp.TaskID, "gate", gn, "invocation_id", blocked.Invocation.InvocationID)
			return w.escalateBlockedCheckpoint(ctx, cp)
		}
		if restored.auto != nil {
			completedGateResults, err = w.recordResumedAutomatic(dispatchCtx, cp, restored, gn, result, err, completedGateResults, invocations)
			if err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}

		if protected || result.AllNotApplicable() {
			record := evaluationRecord(&executor.TaskLease{
				TaskID: cp.TaskID, RequiredEngine: cp.RequiredEngine,
				Contract: executor.TaskContract{Model: cp.Model},
			}, from, to, gn, cp.RetryCount)
			record.Effort = restored.effort
			record.ApplyVerdict(result)
			if err := executor.PersistGateEvaluation(ctx, w.reporter, record, nil); err != nil {
				if protected {
					return &executor.RunStateRecoveryError{Err: err}
				}
				return err
			}
		}

		if !result.Accepted {
			// Gate rejected — escalate. The task needs re-execution, not just
			// re-evaluation, because the workspace state hasn't changed.
			slog.Warn("resumed gate rejected, escalating",
				"task_id", cp.TaskID,
				"gate", gn,
				"violations", len(result.Violations))
			return w.rejectResumedSequence(ctx, cp, gn, result.Violations)
		}

		completedGateResults = append(completedGateResults, result.Results...)

		// Checkpoint progress after each accepted gate so a crash mid-resume
		// continues from the last settled gate instead of re-running every
		// remaining gate from scratch. This mirrors the steady-state workflow
		// path (evaluateGateSequence -> saveWorkflowCheckpoint per passed gate).
		w.saveResumeProgress(ctx, cp, completedGateResults, invocations)

		slog.Info("resumed gate settled",
			"task_id", cp.TaskID,
			"gate", gn)
	}

	if restored.auto.rejected() {
		return w.rejectAutomaticPrefix(ctx, cp, restored.auto)
	}
	return w.settleCheckpointGates(ctx, cp, completedGateResults, protected, evaluatedPass)
}

func (w *WorkerLoop) settleCheckpointGates(ctx context.Context, cp *executor.GateCheckpoint, results []gate.GateResult, protected, evaluatedPass bool) error {
	for _, result := range results {
		evaluatedPass = evaluatedPass || result.IsEvaluatedPass()
	}
	if requiresCompletionEvidence(protected, evaluatedPass) {
		question, err := w.workflowRunner.missingCompletionEvidenceQuestion(ctx)
		if err != nil {
			return err
		}
		reason := executor.EscalationReasonNoEvaluatedGatePass
		metadata := executor.EngineModelMetadata(cp.RequiredEngine, cp.Model)
		metadata["reason"], metadata["worktree_path"] = reason, cp.WorkspacePath
		event := executor.EscalationEvent{TaskID: cp.TaskID, Reason: reason, Question: question, Metadata: metadata}
		if err := w.reportCheckpointEscalation(ctx, cp, event); err != nil {
			return err
		}
		return &executor.HandledRunError{Reason: reason}
	}

	// A gate-only replay cannot prove an invocation of an evidence-bearing
	// engine. Keep its recovery material with the original grant.
	if slices.Contains(w.identity.CompletionEvidenceVersions[cp.RequiredEngine], executor.ExecutionEvidenceVersion) {
		return &executor.RunStateRecoveryError{Err: errors.New(executor.EvidenceUnavailable)}
	}

	if settled, err := w.settleFleetCheckpoint(ctx, cp, results); settled || err != nil {
		return err
	}
	ref, err := w.checkpointWorkspaceResult(ctx, cp)
	if err != nil {
		slog.Error("workspace result recovery required", "task_id", cp.TaskID, "workspace", cp.WorkspacePath,
			"lease_generation", cp.LeaseGeneration, "error", err)
		return err
	}
	slog.Info("all checkpoint gates settled, completing task", "task_id", cp.TaskID)
	result := executor.RunResult{
		Completion:         &executor.CompletionSummary{Scope: executor.CompletionScopeCheckpointResume},
		Success:            true,
		GateResults:        withoutGateEvidence(results),
		WorkspaceResultRef: ref,
	}
	ctx, prepareErr := prepareWorkerTerminal(ctx, executor.TerminalPayload{Kind: executor.TerminalReportComplete, Result: result})
	if prepareErr != nil {
		return prepareErr
	}
	if err := w.reporter.Complete(ctx, cp.LeaseToken, result); err != nil {
		return executor.TerminalReportFailure(executor.TerminalReportComplete, err)
	}
	return nil
}

// settleFleetCheckpoint finishes the terminal selected by a prior publication
// seam. That seam already ran the gates and settled the engine observation.
func (w *WorkerLoop) settleFleetCheckpoint(ctx context.Context, cp *executor.GateCheckpoint, results []gate.GateResult) (bool, error) {
	provider := w.checkpointProvisioner
	if provider == nil {
		provider = w.provisioner
	}
	ctx = executor.WithAttemptDrain(ctx)
	ws, result, err := executor.ReconcileFleetCheckpoint(ctx, provider, cp)
	if ws == nil {
		return false, err
	}
	request := executor.Finalization{}
	var failure *executor.FleetGitPublicationError
	switch {
	case errors.As(err, &failure):
		reason := failure.Reason()
		request.Payload = executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason}
		request.AcceptedResult = errors.Join(&executor.HandledRunError{Reason: reason}, failure)
	case err != nil:
		return true, err
	default:
		if slices.Contains(w.identity.CompletionEvidenceVersions[cp.RequiredEngine], executor.ExecutionEvidenceVersion) {
			return true, &executor.RunStateRecoveryError{Err: errors.New(executor.EvidenceUnavailable)}
		}
		result.Completion = &executor.CompletionSummary{Scope: executor.CompletionScopeCheckpointResume}
		result.Success, result.GateResults = true, withoutGateEvidence(results)
		request.Payload = executor.TerminalPayload{Kind: executor.TerminalReportComplete, Result: result}
	}
	lease := executor.TaskLease{TaskID: cp.TaskID, LeaseToken: cp.LeaseToken, LeaseGeneration: cp.LeaseGeneration}
	config := executor.RunFinalizerConfig{
		Lease: lease, Source: w.reporter, Provisioner: w.provisioner, Checkpoints: w.checkpointStore,
	}
	if handle, ok := ctx.Value(leaseHandleKey{}).(*LeaseHandle); ok {
		config.Admission = handle
	}
	finalizer := executor.NewRunFinalizer(ctx, config)
	finalizer.SetWorkspace(ws)
	return true, finalizer.Finalize(ctx, request)
}

// A checkpoint-only completion cannot establish the last evaluation in a run.
func withoutGateEvidence(results []gate.GateResult) []gate.GateResult {
	for _, result := range results {
		if len(result.Evidence) != 0 {
			clean := slices.Clone(results)
			for i := range clean {
				clean[i].Evidence = nil
			}
			return clean
		}
	}
	return results
}

// checkpointWorkspaceResult is the one place a gate-only resume decides its
// result identity. A managed worker (leaseWorkspace set) names the result from
// the allocation record bound to the checkpoint, and refuses completion when it
// cannot, including for a checkpoint whose record is missing. A nonmanaged
// worker has no result-ref requirement, the same contract CaptureWorkspaceResult
// keeps for a workspace without managed identity, and completes without one.
func (w *WorkerLoop) checkpointWorkspaceResult(ctx context.Context, cp *executor.GateCheckpoint) (*executor.WorkspaceResultRef, error) {
	// A checkpoint carries no lease Git binding, so a fleet worker cannot
	// publish its result here. It retains until resume can reconcile one.
	if executor.RequiresFleetPublication(w.provisioner) || executor.RequiresFleetPublication(w.checkpointProvisioner) {
		return nil, &executor.WorkspaceResultRecoveryError{RootDir: cp.WorkspacePath, Err: executor.ErrFleetResultUnpublished}
	}
	if w.leaseWorkspace == nil {
		return nil, nil
	}
	return executor.CaptureCheckpointWorkspaceResult(ctx, cp)
}

// resumeGateData restores the checkpointed gate payload for resume. The
// workflow path persists WorkflowGateInput so gate runners can receive the
// workspace root plus task context, while the runtime path persists the engine
// output data as an evidence-content string. runtimegates.extractGateInput also
// treats string payloads as workspace roots for back-compat, so string payloads
// are decoded verbatim before checkpointGateInput binds the current root. The
// fallback to WorkspacePath preserves the pre-fix
// resume behavior for empty, null, invalid, or unrecognized checkpoint payloads.
func resumeGateData(cp *executor.GateCheckpoint) any {
	if len(cp.StageOutput) == 0 {
		return cp.WorkspacePath
	}

	var workflowInput WorkflowGateInput
	if err := json.Unmarshal(cp.StageOutput, &workflowInput); err == nil {
		if workflowInput.Root != "" ||
			workflowInput.TaskID != "" ||
			workflowInput.Title != "" ||
			workflowInput.Description != "" ||
			workflowInput.Acceptance != "" {
			workflowInput.Root = cp.WorkspacePath
			return workflowInput
		}
	}

	var evidence *string
	if err := json.Unmarshal(cp.StageOutput, &evidence); err == nil {
		if evidence != nil {
			return *evidence
		}
	}

	if json.Valid(cp.StageOutput) {
		slog.Debug("checkpoint stage output not recognized, falling back to workspace path",
			"task_id", cp.TaskID)
	} else {
		slog.Warn("checkpoint stage output invalid, falling back to workspace path",
			"task_id", cp.TaskID)
	}
	return cp.WorkspacePath
}

// saveResumeProgress persists the in-flight resume state so a crash mid-resume
// continues from the last settled gate (and the possibly-rehydrated workspace
// path) instead of re-rehydrating and re-running every remaining gate. It
// updates only PassedGates, WorkspacePath and the unacknowledged invocations
// on a copy of cp, preserving the raw StageOutput, GateNames, WorkspaceURI,
// RetryCount, CreatedAt, and ExpiresAt so the resume semantics (gate set, TTL,
// evidence payload) are unchanged. The copy is a new save command: resending
// the loaded command id with changed content is a command conflict.
// Best-effort: a save failure is logged but does not abort resume, matching
// saveWorkflowCheckpoint; the result is consulted only before a dispatch.
func (w *WorkerLoop) saveResumeProgress(ctx context.Context, cp *executor.GateCheckpoint, passed []gate.GateResult, invocations *executor.GateInvocationLedger) bool {
	if w.checkpointStore == nil {
		return false
	}
	updated := executor.ReissueCheckpointCommand(*cp)
	updated.PassedGates = append([]gate.GateResult(nil), passed...)
	pending := invocations.Pending()
	updated.Invocations = pending
	if !executor.SaveCheckpointMetered(ctx, w.checkpointStore, updated) {
		return false
	}
	invocations.Acknowledge(pending)
	return true
}

type resumeRunKey struct{}

// resumeInvocationState recovers the state a stored evaluation was recorded
// under. A checkpoint records no workflow state of its own, so the gate's own
// invocation is preferred, then any invocation of the run over the same input.
func resumeInvocationState(cp *executor.GateCheckpoint, gateName, runID, inputHash string) string {
	state := ""
	for _, inv := range cp.Invocations {
		if inv.ExplicitRunID != runID || inv.InputHash != inputHash {
			continue
		}
		if inv.GateName == gateName {
			return inv.State
		}
		if state == "" {
			state = inv.State
		}
	}
	return state
}

// firstInvocationBlock returns the checkpoint's first held refusal, if any.
func firstInvocationBlock(cp *executor.GateCheckpoint) (executor.GateInvocation, bool) {
	for _, inv := range cp.Invocations {
		if inv.Status == executor.GateInvocationHumanBlocked {
			return inv, true
		}
	}
	return executor.GateInvocation{}, false
}

// heldInvocationBlock returns the run's held refusal, if the checkpoint has one.
func heldInvocationBlock(cp *executor.GateCheckpoint, runID string) (executor.GateInvocation, bool) {
	for _, inv := range cp.Invocations {
		if inv.Status == executor.GateInvocationHumanBlocked && inv.ExplicitRunID == runID {
			return inv, true
		}
	}
	return executor.GateInvocation{}, false
}

// escalateBlockedCheckpoint escalates a held refusal and retains the
// checkpoint whether or not the escalation is accepted: the record is what the
// human resolves against and holds the identity that prevents redispatch.
func (w *WorkerLoop) escalateBlockedCheckpoint(ctx context.Context, cp *executor.GateCheckpoint) error {
	if err := w.escalateCheckpoint(ctx, cp, executor.EscalationReasonGateInvocationBlocked); err != nil {
		return err
	}
	return &executor.HandledRunError{Reason: executor.EscalationReasonGateInvocationBlocked}
}

// deleteAndEscalate keeps recoverable evidence until escalation is accepted.
func (w *WorkerLoop) deleteAndEscalate(ctx context.Context, cp *executor.GateCheckpoint, reason string) error {
	// Rehydration may have been interrupted before reaching this fallback.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err := w.escalateCheckpoint(ctx, cp, reason); err != nil {
		return err
	}
	w.cleanupCheckpoint(ctx, cp.TaskID)
	return &executor.HandledRunError{Reason: reason}
}

func (w *WorkerLoop) escalateCheckpoint(ctx context.Context, cp *executor.GateCheckpoint, reason string) error {
	event := executor.EscalationEvent{
		TaskID:   cp.TaskID,
		Reason:   reason,
		Metadata: executor.EngineModelMetadata(cp.RequiredEngine, cp.Model),
	}
	return w.reportCheckpointEscalation(ctx, cp, event)
}

func (w *WorkerLoop) reportCheckpointEscalation(ctx context.Context, cp *executor.GateCheckpoint, event executor.EscalationEvent) error {
	var err error
	executor.CompleteEscalationPrompt(ctx, &event)
	if _, captured := ctx.Value(leaseHandleKey{}).(*LeaseHandle); captured {
		ctx, err = prepareWorkerTerminal(ctx, executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event})
		if err != nil {
			return err
		}
	}
	if err := w.reporter.Escalate(ctx, cp.LeaseToken, event); err != nil {
		return executor.TerminalReportFailure(executor.TerminalReportEscalate, err)
	}
	return nil
}

// pruneCheckpoint escalates an unusable checkpoint under its bound
// acquisition and deletes it only after the escalation is accepted: a refused
// report leaves the row as the only evidence. The delete runs on a detached
// context that keeps the captured lease binding. Prunes are counted
// separately from ordinary post-report deletions, only on success.
func (w *WorkerLoop) pruneCheckpoint(ctx context.Context, cp *executor.GateCheckpoint, reason string) error {
	taskID := cp.TaskID
	slog.Warn("pruning unusable checkpoint", "task_id", taskID, "reason", reason)
	key := "startup:" + uuid.NewString()
	w.runs.registerDelivery(key, taskID)
	deadline := time.Now().Add(workerDrainBudget)
	reportCtx, stop := context.WithDeadline(ctx, deadline)
	reportErr := w.escalateCheckpoint(reportCtx, cp, reason)
	stop()
	if reportErr == nil {
		w.runs.confirmDelivery(key)
	} else {
		w.runs.failDelivery(key, reportErr)
	}
	if ctx.Err() == nil && time.Now().Before(deadline) {
		w.runs.discardDelivery(key)
	}
	if reportErr != nil {
		slog.Error("checkpoint retained: pruning escalation was not accepted", "task_id", taskID, "reason", reason, "error", reportErr)
		return reportErr
	}
	if w.checkpointStore == nil || executor.LeaseLossFromContext(ctx) != nil {
		return nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), workerDrainBudget)
	defer cancel()
	if err := w.checkpointStore.DeleteCheckpoint(cleanupCtx, taskID); err != nil {
		slog.Error("checkpoint prune failed", "task_id", taskID, "reason", reason, "error", err)
		return nil
	}
	if reason == "CHECKPOINT_EXPIRED" {
		executor.GlobalCheckpointMetrics.PruneExpiredTotal.Add(1)
	} else {
		executor.GlobalCheckpointMetrics.PruneCorruptTotal.Add(1)
	}
	return nil
}

// cleanupCheckpoint deletes a checkpoint through the shared metered helper.
// Errors are logged but not propagated.
//
// Lease loss is checked on the original context before detaching; a skipped
// delete does not confirm checkpoint clearance.
//
// The deletion uses a context detached from the resume loop's cancellation:
// callers reach this function *after* the task has already been completed or
// escalated, so the cleanup must outlive any cancel triggered by that
// completion (e.g. a test that wakes on doneCh and immediately cancels the
// worker context). Without WithoutCancel, the SQLite delete races the cancel
// and returns context.Canceled, leaving an orphaned checkpoint that breaks
// resume idempotency.
func (w *WorkerLoop) cleanupCheckpoint(ctx context.Context, taskID string) bool {
	if executor.LeaseLossFromContext(ctx) != nil {
		return false
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), workerDrainBudget)
	defer cancel()
	if w.checkpointStore == nil {
		return true
	}
	return executor.DeleteCheckpointMetered(cleanupCtx, w.checkpointStore, taskID)
}

func (w *WorkerLoop) rejectAutomaticPrefix(ctx context.Context, cp *executor.GateCheckpoint, a *automaticProgress) error {
	for _, v := range a.Prefix {
		if v.Outcome == executor.GateEvaluationOutcomeRejected {
			return w.rejectResumedSequence(ctx, cp, v.Gate, nil)
		}
	}
	return w.rejectResumedSequence(ctx, cp, "", nil)
}
func (w *WorkerLoop) rejectResumedSequence(ctx context.Context, cp *executor.GateCheckpoint, name string, findings []gate.Violation) error {
	if escErr := w.reportGateStop(ctx, cp, executor.EscalationPromptInput{Reason: "GATE_REJECTED_ON_RESUME", Gate: name, Findings: findings}); escErr != nil {
		return escErr
	}
	return &executor.HandledRunError{Reason: "GATE_REJECTED_ON_RESUME"}
}

func (w *WorkerLoop) reportGateStop(ctx context.Context, cp *executor.GateCheckpoint, in executor.EscalationPromptInput) error {
	in.Source = executor.GatePrompt
	e := executor.EscalationEvent{TaskID: cp.TaskID, Reason: in.Reason, Metadata: executor.EngineModelMetadata(cp.RequiredEngine, cp.Model)}
	executor.BuildEscalationPrompt(ctx, in).Apply(&e)
	e.Metadata["gate_name"] = in.Gate
	if in.Reason == executor.EscalationReasonGateUnavailable {
		e.Metadata["unavailability_class"] = in.Class
		e.Metadata["unavailable_reason"] = in.Cause
		e.Metadata["policy_action"] = in.Action
	}
	return w.reportCheckpointEscalation(ctx, cp, e)
}
