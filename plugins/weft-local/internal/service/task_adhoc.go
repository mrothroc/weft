package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
	"wefthq.dev/weft/sdlc-contract/authorship"
)

type AdhocTaskCommand = daemonproto.TaskAdhocCommand

type AdhocTaskCoordinator struct {
	Store         storage.Store
	Root, StoreID string
	Attachment    daemonproto.AdhocAttachmentScope
	Bootstrap     daemonproto.AdhocIssuerBootstrap
	Now           func() time.Time
	TaskService   func(storage.Store) *TaskService
	RangeStart    func(context.Context, storage.Store, daemonproto.TaskRangePosition) (string, error)
}

func (c *AdhocTaskCoordinator) configured() error {
	if c.Store == nil || (reflect.ValueOf(c.Store).Kind() == reflect.Pointer && reflect.ValueOf(c.Store).IsNil()) || c.TaskService == nil {
		return model.ErrConflict
	}
	if c.Bootstrap.Version != 1 || c.Bootstrap.Audience != c.Attachment.Audience || len(c.Bootstrap.Keys) == 0 || c.Attachment.SourceRoot != c.Root || c.Attachment.StoreID != c.StoreID {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	return nil
}
func (c *AdhocTaskCoordinator) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}
func (c *AdhocTaskCoordinator) authenticate(p daemonproto.AdhocEffectParams) (daemonproto.VerifiedAdhocReference, error) {
	if err := c.configured(); err != nil {
		return daemonproto.VerifiedAdhocReference{}, err
	}
	if p.Operation.Scope.Attachment() != c.Attachment {
		return daemonproto.VerifiedAdhocReference{}, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	return daemonproto.AuthenticateAdhocEffectReference(p, daemonproto.AdhocEffectTrust{Scope: p.Operation.Scope, Keys: c.Bootstrap.Keys})
}
func (c *AdhocTaskCoordinator) Inspect(ctx context.Context, p daemonproto.AdhocEffectParams) (r daemonproto.AdhocEffectResult, err error) {
	if _, err = c.authenticate(p); err != nil {
		return r, err
	}
	err = storage.ReadTx(ctx, c.Store, func(tx storage.Store) error { var e error; r, e = sqlite.ReadAdhocEffectReceipt(ctx, tx, p); return e })
	if errors.Is(err, sql.ErrNoRows) {
		return r, daemonproto.AdhocReferenceFailure("adhoc_reference_receipt_missing")
	}
	return r, err
}

// Admission, historical lookup, policy mutation and unique consumption all run
// inside the provider's native transaction. No host database/clock is consulted.
func (c *AdhocTaskCoordinator) Apply(ctx context.Context, p daemonproto.AdhocEffectParams) (daemonproto.AdhocEffectResult, error) {
	return c.applyWithStep(ctx, p, c.step, nil)
}

// applyWithStep keeps opt-in publication inside the existing signed effect owner.
// The historical callback may only reconcile original evidence, never mutate.
func (c *AdhocTaskCoordinator) applyWithStep(ctx context.Context, p daemonproto.AdhocEffectParams, step func(context.Context, storage.Store, daemonproto.AdhocEffectParams, AdhocTaskCommand, *ClaimReceipt) (string, error), historical func(context.Context, storage.Store, daemonproto.AdhocEffectResult) error) (result daemonproto.AdhocEffectResult, err error) {
	if _, err = c.authenticate(p); err != nil {
		return result, err
	}
	err = c.Store.WithTx(ctx, func(tx storage.Store) error {
		if e := sqlite.AdhocTaskWriter(ctx, tx); e != nil {
			return e
		}
		verified, e := c.authenticate(p)
		if e != nil {
			return e
		}
		if e = sqlite.RecordAdhocIssuerKey(ctx, tx, p.Reference.Claims.KeyID, c.Bootstrap.Keys[p.Reference.Claims.KeyID]); e != nil {
			return e
		}
		if result, e = sqlite.ReadAdhocEffectReceipt(ctx, tx, p); e == nil {
			if historical != nil {
				return historical(ctx, tx, result)
			}
			return nil
		} else if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		// Resample time in each callback attempt, including any provider retry.
		if e = verified.FirstUseAt(c.now(), time.Duration(c.Bootstrap.ClockSkewNS)); e != nil {
			return e
		}
		if e = sqlite.CheckAdhocTaskScope(ctx, tx, p.Operation.Scope); e != nil {
			return e
		}
		if e = sqlite.CheckAdhocOperationAvailable(ctx, tx, p.Reference.Claims.IssuerID, p.Operation.OperationID); e != nil {
			return e
		}
		// Acquisition mismatches are typed protocol refusals, not policy receipts.
		// Historical lookup above remains independent of the current guard.
		if p.Operation.Kind != "reserve" {
			if _, e = sqlite.RequireAdhocReferenceGuard(ctx, tx, p); e != nil {
				return e
			}
		}
		command, e := daemonproto.DecodeTaskAdhocCommand(p.Operation.Command)
		if e != nil {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_invalid")
		}
		if (command.Reconcile != nil || command.RangePrecondition != nil) && p.Operation.Kind != "reserve" || command.Event != nil && p.Operation.Kind != "escalate" || command.Artifact != nil && p.Operation.Kind != "artifact" {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_invalid")
		}
		scoped := sqlite.AdhocMutationContext(ctx, p.Operation.BindingID)
		if e = sqlite.AdhocSavepoint(scoped, tx, true); e != nil {
			return e
		}
		var claim ClaimReceipt
		phase, effectErr := step(scoped, tx, p, command, &claim)
		var ack *executor.ArtifactAck
		if effectErr == nil && p.Operation.Kind == "artifact" {
			if command.Artifact == nil || command.Artifact.Binding.TaskRef != p.Operation.Scope.TaskRef {
				effectErr = executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", nil)
			} else {
				ack, effectErr = c.runArtifact(p).Invoke(scoped, tx, c.TaskService(tx).InTransaction(tx), *command.Artifact, command.ArtifactFeedbackVersion)
			}
		}
		refusal, refusalKind, artifactReason := "", "", ""
		if effectErr != nil {
			if e = sqlite.AdhocSavepoint(scoped, tx, false); e != nil {
				return e
			}
			phase = "refused"
			refusal = effectErr.Error()
			if errors.Is(effectErr, errFixPositionChanged) {
				refusalKind = "fix_position_changed"
			}
			var denied *shared.ClaimAuthorshipDenied
			if errors.As(effectErr, &denied) && denied.Outcome == string(authorship.OutcomeMismatch) {
				refusalKind = "claim_authorship_mismatch"
			}
			if errors.Is(effectErr, errClaimAlreadyHeld) {
				refusalKind = "claim_already_held"
			}
			var unchecked *taskpolicy.ReleaseCheckRequiredError
			if errors.As(effectErr, &unchecked) {
				refusal = unchecked.Error()
			}
			var claimRefusal *daemonproto.AdhocClaimRefusalError
			if errors.As(effectErr, &claimRefusal) {
				refusal, refusalKind = claimRefusal.Error(), claimRefusal.ReasonCode()
			}
			var release *taskpolicy.ReleaseStateMismatch
			if errors.As(effectErr, &release) {
				refusal, refusalKind = release.Error(), "release_not_in_progress"
			}
			if p.Operation.Kind == "artifact" {
				artifactReason = "ARTIFACT_HOOK_FAILED"
				var failure *executor.ArtifactError
				if errors.As(effectErr, &failure) && slices.Contains(executor.ArtifactFailureReasons(), failure.Reason) {
					artifactReason = failure.Reason
					if artifactReason == "ARTIFACT_VERDICT_INVALID" && errors.Is(failure, errInvalidFindingSeverity) {
						refusalKind = daemonproto.RefusalKindArtifactOutputRewrite
					}
				}
			}
		}
		receipt, e := daemonproto.NewAdhocEffectReceipt(p, phase, refusal)
		if e != nil {
			return e
		}
		receipt.RefusalKind = refusalKind
		receipt.ArtifactReason = artifactReason
		if effectErr == nil {
			if command.Fix != nil {
				receipt.Fix = &daemonproto.FixAck{Version: 1, History: claim.fixHistory}
			}
			if command.ClaimPolicy != nil {
				receipt.ClaimResult = &daemonproto.AdhocClaimResult{Version: command.ClaimPolicy.Version, Performed: claim.Authorship != nil}
				if a := claim.Authorship; a != nil {
					receipt.ClaimResult.Assessment = &daemonproto.ClaimAssessment{Outcome: a.Outcome, Reason: a.Reason}
				}
			}
			receipt.Crash = command.Crash
			receipt.RecoverFailure = command.RecoverFailure
			if p.Operation.Kind == "release" {
				ok, e := sqlite.ReleasedCrash(scoped, tx, receipt.IssuerID, p.Operation.BindingID)
				if e != nil {
					return e
				}
				if ok {
					task, e := tx.GetTask(scoped, p.Operation.Scope.TaskRef)
					if e != nil {
						return e
					}
					receipt.ReleasedVersion = &task.UpdatedAt
				}
			}
			if p.Operation.Kind == "state" && claim.Authorship != nil {
				receipt.Implementation = &daemonproto.ClaimAssessment{Outcome: claim.Authorship.Outcome, Reason: claim.Authorship.Reason}
			}
			receipt.Artifact = ack
			if p.Operation.Kind == "escalate" {
				receipt.Event = command.Event
			}
		}
		if e = sqlite.PutAdhocEffectReceipt(scoped, tx, p, receipt, c.now()); e != nil {
			return e
		}
		result = daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt}
		return nil
	})
	return result, err
}
func (c *AdhocTaskCoordinator) Cancel(ctx context.Context, p daemonproto.AdhocCancelParams) (result daemonproto.AdhocCancelResult, err error) {
	if err = c.configured(); err != nil {
		return result, err
	}
	if p.Reference.Claims.Attachment() != c.Attachment {
		return result, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	trust := daemonproto.AdhocEffectTrust{Scope: p.Reference.Claims.AdhocEffectScope, Keys: c.Bootstrap.Keys}
	if _, err = daemonproto.AuthenticateAdhocCancellation(p, trust); err != nil {
		return result, err
	}
	err = c.Store.WithTx(ctx, func(tx storage.Store) error {
		if e := sqlite.AdhocTaskWriter(ctx, tx); e != nil {
			return e
		}
		verified, e := daemonproto.AuthenticateAdhocCancellation(p, trust)
		if e != nil {
			return e
		}
		if e = sqlite.RecordAdhocIssuerKey(ctx, tx, p.Reference.Claims.KeyID, c.Bootstrap.Keys[p.Reference.Claims.KeyID]); e != nil {
			return e
		}
		if result, e = sqlite.ReadAdhocCancellation(ctx, tx, p); e == nil {
			return nil
		} else if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if e = verified.FirstUseAt(c.now(), time.Duration(c.Bootstrap.ClockSkewNS)); e != nil {
			return e
		}
		if e = sqlite.CheckAdhocOperationAvailable(ctx, tx, p.Claims.IssuerID, p.Claims.OperationID); e != nil {
			return e
		}
		result, e = sqlite.PutAdhocCancellation(ctx, tx, p, c.now())
		return e
	})
	return result, err
}

var errClaimAlreadyHeld = errors.New("claim handoff requires a new claim")

func (c *AdhocTaskCoordinator) step(ctx context.Context, tx storage.Store, p daemonproto.AdhocEffectParams, cmd AdhocTaskCommand, claim *ClaimReceipt) (string, error) {
	i := p.Operation
	taskID := i.Scope.TaskRef
	svc := c.TaskService(tx).InTransaction(tx)
	if p.Operation.Kind == "reserve" {
		if cmd.Reconcile != nil {
			if err := checkReconcileReserve(ctx, tx, c.Root, taskID, cmd.Reconcile); err != nil {
				return "", err
			}
		}
		if err := svc.checkRangeReserve(ctx, tx, taskID, c.StoreID, cmd); err != nil {
			return "", err
		}
		if cmd.RangePrecondition != nil {
			if c.RangeStart == nil {
				return "", fmt.Errorf("range position mapping unavailable: %w", model.ErrInvalid)
			}
			start, err := c.RangeStart(ctx, tx, cmd.RangePrecondition.Position)
			if err != nil {
				return "", err
			}
			if start != cmd.RangePrecondition.Entry {
				return "", fmt.Errorf("RANGE_POSITION_CHANGED: entry %q current %q: %w", cmd.RangePrecondition.Entry, start, model.ErrConflict)
			}
		}
		if err := sqlite.ReserveAdhocReferenceGuard(ctx, tx, p); err != nil {
			return "", err
		}
		if cmd.Fix != nil {
			id, e := c.reopenFix(ctx, tx, svc, cmd.Fix, i.ActorID)
			if e != nil {
				return "", e
			}
			claim.fixHistory = id
		}
		task, err := tx.GetTask(ctx, taskID)
		if err != nil {
			return "", err
		}
		if cmd.RecoverFailure != "" {
			if svc.workflowDefinitions == nil || cmd.ExpectedUpdatedAt == nil {
				return "", model.ErrConflict
			}
			def, e := svc.workflowDefinitions.ProcessDefinitionForTask(ctx, task)
			if e != nil {
				return "", e
			}
			r, e := ReviewRecovery(ctx, tx, task, def)
			if e != nil {
				return "", e
			}
			if r == nil || executor.ArtifactDigest(r) != cmd.RecoveryDigest || r.FailureID != cmd.RecoverFailure || !r.Updated.Equal(*cmd.ExpectedUpdatedAt) || r.Scope != i.Scope || r.Publication.Binding.Actor != i.ActorID || r.Publication.Binding.RunID != i.Run.PredecessorRunID {
				return "", model.ErrConflict
			}
			task, err = svc.TransitionTask(ctx, taskID, TaskTransitionCommand{Status: model.TaskStatusTodo, ExpectedUpdatedAt: &task.UpdatedAt, ChangedBy: i.ActorID, RequireAudit: true, Reason: "resume review after " + r.FailureID})
			if err != nil {
				return "", err
			}
		}
		var waiver ClaimWaiver
		if policy := cmd.ClaimPolicy; policy != nil && policy.Handoff != nil {
			if task.ClaimedBy == i.ActorID {
				return "", errClaimAlreadyHeld
			}
			waiver = ClaimWaiver{Actor: policy.Handoff.Actor, Reason: policy.Handoff.Reason}
		}
		if task.ClaimedBy != i.ActorID {
			if _, err := svc.ClaimForCompletionLock(ctx, taskID, i.ActorID, WithClaimWaiver(waiver), WithClaimReceipt(claim)); err != nil {
				if current, readErr := tx.GetTask(ctx, taskID); readErr == nil {
					task = current
				}
				return "", adhocClaimFailure(ctx, svc, task, i.ActorID, err)
			}
			if cmd.ClaimPolicy != nil && claim.Authorship == nil {
				return "", errors.New("claim assessment unavailable")
			}
		}
		task, err = tx.GetTask(ctx, taskID)
		if err != nil {
			return "", err
		}
		if task.ClaimedBy != i.ActorID {
			return "", adhocClaimFailure(ctx, svc, task, i.ActorID, model.ErrConflict)
		}
		if cmd.RecoverFailure != "" {
			task, err = svc.TransitionTask(ctx, taskID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, ExpectedUpdatedAt: &task.UpdatedAt, ChangedBy: i.ActorID, RequireAudit: true, Reason: "restore stored design for independent review"})
			if err != nil {
				return "", err
			}
		}
		if _, err := svc.UpdateData(ctx, taskID, TaskDataUpdate{ExpectedUpdatedAt: &task.UpdatedAt, Fields: TaskDataFields{LockedBy: &i.ActorID}}); err != nil {
			return "", err
		}
		if _, err := tx.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: i.ActorID, TaskID: taskID, RepoRoot: c.Root, ExecutionSource: "daemon.adhoc", Metadata: map[string]string{"adhoc_binding_id": i.BindingID, "run_id": i.Run.RunID}}); err != nil {
			return "", err
		}
		return "reserved", nil
	}
	phase, err := sqlite.RequireAdhocReferenceGuard(ctx, tx, p)
	if err != nil {
		return "", err
	}
	if p.Operation.Kind == "release" {
		return "closed", sqlite.ReleaseAdhocReferenceGuard(ctx, tx, p)
	}
	if p.Operation.Kind == "close" {
		return "closing", sqlite.SetAdhocReferenceGuardPhase(ctx, tx, p, "closing")
	}
	if p.Operation.Kind == "activate" {
		if phase != "reserved" {
			return "", model.ErrConflict
		}
		if err := svc.BeginDispatchedWork(ctx, taskID, i.ActorID, "adhoc:"+i.BindingID); err != nil {
			return "", err
		}
		return "active", sqlite.SetAdhocReferenceGuardPhase(ctx, tx, p, "active")
	}
	task, err := requireAdhocActiveTask(ctx, tx, p, cmd, phase)
	if err != nil {
		return "", err
	}
	switch p.Operation.Kind {
	case "artifact":
		if cmd.Artifact == nil {
			return "", model.ErrInvalid
		}
	case "progress":
		_, err = svc.LogProgress(ctx, taskID, i.ActorID, cmd.Percentage, cmd.Message)
	case "state":
		if cmd.From == "design_resume" && cmd.State == "design_claimed" && i.Run.PredecessorRunID != "" {
			ok, e := sqlite.RecoveredReserve(ctx, tx, i.BindingID)
			if e != nil {
				return "", e
			}
			if ok {
				a, e := svc.evaluateClaimAuthorship(ctx, task, i.ActorID, ClaimWaiver{})
				if e != nil {
					return "", e
				}
				if a.Outcome != string(authorship.OutcomeMatch) {
					return "", model.ErrConflict
				}
				claim.Authorship = &ClaimAuthorshipSummary{Outcome: a.Outcome, Reason: a.Reason}
			}
		}
		err = svc.EnterWorkflowState(ctx, taskID, i.ActorID, cmd.From, cmd.State)
	case "gate":
		if cmd.Gate == nil {
			return "", model.ErrInvalid
		}
		err = svc.RecordGateEvaluation(ctx, taskID, i.ActorID, *cmd.Gate)
	case "complete":
		if cmd.Result == nil {
			return "", fmt.Errorf("complete effect requires a run result: %w", model.ErrInvalid)
		}
		summary := "run_id=" + i.Run.RunID + "; " + executor.FormatCompletionSummary(*cmd.Result)
		if cmd.Message != "" {
			summary += "; output=" + cmd.Message
		}
		_, err = svc.CompleteTo(ctx, taskID, i.ActorID, summary, TaskCompletionCommand{RunCompletion: runCompletionForID(i.Run.RunID, cmd.Result)})
	case "fail":
		problem, checkErr := sqlite.EnvironmentFailure(cmd.Message)
		if checkErr != nil {
			return "", checkErr
		}
		intent := TaskClaimClearIntent{ChangedBy: i.ActorID, Reason: cmd.Message, ExpectedUpdatedAt: &task.UpdatedAt, Force: true}
		if problem == nil {
			_, err = svc.failAdhocTask(ctx, task, intent)
			break
		}
		// An environment stop needs operator intervention even for approved designs.
		if _, err = svc.FailTask(ctx, taskID, intent); err == nil {
			err = sqlite.RecordEnvironmentProblem(ctx, tx, sqlite.EnvironmentTerminal{
				Source: "adhoc", Root: i.Scope.SourceRoot, TaskID: taskID, RunID: i.Run.RunID, Attempt: i.Run.Attempt,
				ExecutionID: i.ExecutionID, Generation: i.LeaseGeneration, Operation: i.OperationID,
			}, *problem, c.now())
		}
	case "escalate":
		event := executor.EscalationEvent{Reason: cmd.Message}
		if cmd.Event != nil {
			if (cmd.Event.TaskID != "" && cmd.Event.TaskID != taskID) || (cmd.Message != "" && cmd.Message != cmd.Event.Reason) {
				return "", model.ErrInvalid
			}
			event = *cmd.Event
		}
		event.Metadata = maps.Clone(event.Metadata)
		if event.Metadata == nil {
			event.Metadata = make(map[string]string)
		}
		event.Metadata["run_id"] = i.Run.RunID
		_, pending, freezeErr := storage.FreezeEscalationIntent(taskID, c.Root, i.OperationID, event, c.now())
		if freezeErr != nil {
			return "", freezeErr
		}
		pauseCtx, scopeErr := sqlite.AuthorizeAdhocEscalationPause(ctx, tx, p)
		if scopeErr != nil {
			return "", scopeErr
		}
		svc.escalationPause, _ = tx.(storage.EscalationPauseStore)
		_, err = svc.PauseTaskWithEscalation(pauseCtx, taskID, TaskPauseEscalationCommand{
			ChangedBy: i.ActorID, Reason: event.Reason, ExpectedUpdatedAt: &task.UpdatedAt, Force: true, Pending: pending,
		})
	default:
		return "", fmt.Errorf("unsupported task command: %w", model.ErrInvalid)
	}
	if err != nil {
		return "", err
	}
	if p.Operation.Kind == "complete" || p.Operation.Kind == "fail" || p.Operation.Kind == "escalate" {
		return "closing", sqlite.SetAdhocReferenceGuardPhase(ctx, tx, p, "closing")
	}
	return "active", nil
}

// runCompletionForID captures the completing run's identity and delivered
// result ref. Branch, base and head are absent when the run produced no
// workspace result ref.
func runCompletionForID(runID string, result *executor.RunResult) *taskaudit.RunCompletion {
	run := &taskaudit.RunCompletion{RunID: runID}
	if ref := result.WorkspaceResultRef; ref != nil {
		run.ResultBranch = ref.Branch
		run.ResultBaseCommit = ref.BaseCommit
		run.ResultHeadCommit = ref.HeadCommit
	}
	return run
}

// requireAdhocActiveTask shares the signed owner's task checks with the inactive
// publication composition. It must run under the caller's native writer.
func requireAdhocActiveTask(ctx context.Context, tx storage.Store, p daemonproto.AdhocEffectParams, cmd AdhocTaskCommand, phase string) (*model.Task, error) {
	if phase != "active" {
		return nil, model.ErrConflict
	}
	task, err := tx.GetTask(ctx, p.Operation.Scope.TaskRef)
	if err != nil {
		return nil, err
	}
	if task.LockedBy != p.Operation.ActorID || task.ClaimedBy != p.Operation.ActorID {
		return nil, model.ErrConflict
	}
	if cmd.ExpectedUpdatedAt != nil && !task.UpdatedAt.Equal(*cmd.ExpectedUpdatedAt) {
		return nil, model.ErrConflict
	}
	return task, nil
}

// adhocClaimFailure types only the two claim states an ad hoc reservation can
// refuse: another actor's live claim, or a status the task's process cannot
// claim. Other claim failures keep their original error so unrelated policy
// refusals do not acquire a misleading reason.
func adhocClaimFailure(ctx context.Context, svc *TaskService, task *model.Task, actor string, err error) error {
	if task == nil || err == nil {
		return err
	}
	var denied *shared.ClaimAuthorshipDenied
	if errors.As(err, &denied) {
		return err
	}
	reason := ""
	trimmedActor := strings.TrimSpace(actor)
	claimedBy := strings.TrimSpace(task.ClaimedBy)
	if (task.Status == model.TaskStatusClaimed || task.Status == model.TaskStatusInProgress) &&
		claimedBy != "" && claimedBy != trimmedActor && errors.Is(err, model.ErrConflict) {
		reason = daemonproto.RefusalKindClaimedByOther
	} else if errors.Is(err, model.ErrInvalid) && !adhocStatusClaimable(ctx, svc, task) {
		reason = daemonproto.RefusalKindStatusNotClaimable
	}
	if reason == "" {
		return err
	}
	typed, wrapErr := daemonproto.NewAdhocClaimRefusalError(reason, err)
	if wrapErr != nil {
		return err
	}
	return typed
}

func adhocStatusClaimable(ctx context.Context, svc *TaskService, task *model.Task) bool {
	rp, err := svc.resolveProcessForTask(ctx, task)
	if err != nil {
		return true
	}
	if rp != nil {
		return rp.Definition.ClaimableStates()[string(task.Status)]
	}
	switch task.Status {
	case model.TaskStatusTodo, model.TaskStatusReadyForImplementation, model.TaskStatusNeedsDesign:
		return true
	default:
		return false
	}
}
