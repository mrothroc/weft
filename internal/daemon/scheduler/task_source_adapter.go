// Package scheduler provides the task dispatch and scheduling infrastructure
// for the weft daemon.
//
// This file implements LocalTaskSource, an adapter that bridges
// core/executor.TaskSource to the provider's TaskClaimer, TaskUpdater and
// EscalationCreator ports. Worker handlers reuse it after acquisition fencing;
// it is not a scheduler execution path.
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/event"
	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/taskevents"
)

// eventStatus derives the passive-notification status string from a neutral
// taskevents event type (e.g. "task.completed" -> "completed"). The status
// label is a mechanical function of the event-type vocabulary owned by
// internal/taskevents; the generic scheduler does NOT hardcode SDLC status-name
// string literals of its own.
func eventStatus(eventType string) string {
	return strings.TrimPrefix(eventType, "task.")
}

// GateEvaluationRecorderPort is the narrow capability LocalTaskSource needs to
// durably record a gate-evaluation disposition. core/executor declares the
// same-shaped interface (GateEvaluationRecorder) and asserts a TaskSource
// against it before applying an unavailable policy; this local port keeps the
// adapter's dependency list honest about what it actually calls.
type GateEvaluationRecorderPort interface {
	RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error
}

// LocalTaskSource implements core/executor.TaskSource for provider worker handlers.
// Its input token names the task after the handler has fenced the worker grant.
// AckTask adds no lease or terminal authority; the outer worker transaction owns it.
type LocalTaskSource struct {
	progressObserver func(context.Context, string, int, string)
	claimer          TaskClaimReleaser
	updater          event.TaskUpdater
	escalation       event.EscalationCreator
	publisher        taskevents.Publisher
	recorder         GateEvaluationRecorderPort
}

func (s *LocalTaskSource) SetProgressObserver(fn func(context.Context, string, int, string)) {
	s.progressObserver = fn
}
func localAcquisitionAdmission(ctx context.Context) error {
	owner := QueueLeaseFromContext(ctx)
	if owner == nil || owner.CanSettle() {
		return nil
	}
	w, _ := queuecontract.AcquisitionFromContext(ctx)
	return &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: w.AcquisitionID, TaskID: w.Item.Key, Lease: executor.LeaseRef{Token: w.LeaseToken, Generation: w.Generation}, Reason: executor.LeaseLossRenewalRefused}}
}

// compile-time proof that LocalTaskSource satisfies core/executor's recorder
// port. This assertion is WHY RecordGateEvaluation must fail closed rather than
// nil-return when no recorder is wired — see that method's doc.
var _ executor.GateEvaluationRecorder = (*LocalTaskSource)(nil)
var _ executor.WorkflowStateReporter = (*LocalTaskSource)(nil)

// NewLocalTaskSource creates a LocalTaskSource with the given dependencies.
// The claimer is a TaskClaimReleaser: LocalTaskSource only ever RELEASES a
// claim (Complete, Escalate). Failure marking goes through updater.FailTask,
// the task-id-keyed lifecycle surface, not the claimer — so a backend whose
// claim surface advertises only Release (e.g. the plugin lifecycle backend)
// satisfies this dependency.
func NewLocalTaskSource(claimer TaskClaimReleaser, updater event.TaskUpdater, escalation event.EscalationCreator) *LocalTaskSource {
	return &LocalTaskSource{
		claimer:    claimer,
		updater:    updater,
		escalation: escalation,
	}
}

// SetEventPublisher configures passive terminal-task notifications for local
// daemon execution. Publish failures are non-fatal and do not block task state
// transitions.
func (s *LocalTaskSource) SetEventPublisher(publisher taskevents.Publisher) {
	s.publisher = publisher
}

// SetGateEvaluationRecorder wires the port that durably records an unavailable
// gate disposition. It is a setter rather than a NewLocalTaskSource parameter
// so existing constructors (notably the composition root in internal/cli) keep
// compiling unchanged.
//
// ⚠️ Go methods are static, so declaring RecordGateEvaluation below makes
// *LocalTaskSource satisfy core/executor.GateEvaluationRecorder
// UNCONDITIONALLY — including when no recorder was injected. Before this
// method existed the assertion at core/executor/runtime_unavailable.go:49
// failed and RunnerRuntime returned GateEvaluationRecoveryError{recorder
// unavailable}. Now the assertion always succeeds and the "nothing wired" case
// arrives here instead, so this method MUST fail closed; the failure is
// documented on RecordGateEvaluation.
func (s *LocalTaskSource) SetGateEvaluationRecorder(recorder GateEvaluationRecorderPort) {
	s.recorder = recorder
}

// RecordGateEvaluation delegates the disposition row to the wired recorder.
//
// ⛔ It FAILS CLOSED when no recorder is configured. It must never nil-panic
// and must never return nil. Returning nil would be the worst possible outcome:
// core/executor treats a nil return as "the disposition is durably recorded",
// so the escalate/pass/fail action would proceed on a lie and the audit gap
// this task exists to close would become INVISIBLE instead of merely broken.
//
// The returned error is wrapped by core/executor into
// GateEvaluationRecoveryError{fmt.Errorf("gate evaluation audit delivery: %w",
// err)} (runtime_unavailable.go:54) — the same typed class as the former
// missing-recorder error, so callers classify it identically; only the message
// changes from "recorder unavailable" to the delivery cause named here.
func (s *LocalTaskSource) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	if err := localAcquisitionAdmission(ctx); err != nil {
		return err
	}
	if s == nil || s.recorder == nil {
		return errors.New("local task source has no gate evaluation recorder configured")
	}
	return s.recorder.RecordGateEvaluation(ctx, record)
}

// AckTask is a no-op for local mode. Local tasks are already claimed by the
// daemon's dispatch loop; no additional lease acknowledgment is needed.
func (s *LocalTaskSource) AckTask(_ context.Context, _ string) error {
	return nil
}

// Progress reports task progress via the TaskUpdater. The leaseToken is used
// directly as the taskID.
func (s *LocalTaskSource) Progress(ctx context.Context, leaseToken string, percentage int, message string) error {
	if err := localAcquisitionAdmission(ctx); err != nil {
		return err
	}
	if err := s.updater.LogProgress(ctx, leaseToken, percentage, message); err != nil {
		return err
	}
	if s.progressObserver != nil && localAcquisitionAdmission(ctx) == nil {
		s.progressObserver(ctx, leaseToken, percentage, message)
	}
	return nil
}

// EnterWorkflowState forwards the required neutral workflow extension.
func (s *LocalTaskSource) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	if err := localAcquisitionAdmission(ctx); err != nil {
		return err
	}
	if s == nil || s.updater == nil {
		return executor.NormalizeProgressReportError(ctx, errors.New("workflow state updater unavailable"))
	}
	reporter, ok := s.updater.(executor.WorkflowStateReporter)
	if !ok {
		return executor.NormalizeProgressReportError(ctx, errors.New("workflow state updater unavailable"))
	}
	return executor.NormalizeProgressReportError(ctx, reporter.EnterWorkflowState(ctx, token, from, state))
}

// Complete marks the task as completed. It calls CompleteTask on the updater
// with a summary derived from the RunResult, then releases the claim.
func (s *LocalTaskSource) Complete(ctx context.Context, leaseToken string, result executor.RunResult) error {
	if err := localAcquisitionAdmission(ctx); err != nil {
		return err
	}
	summary := executor.FormatCompletionSummary(result)

	if err := s.updater.CompleteTask(ctx, leaseToken, summary); err != nil {
		return fmt.Errorf("complete task: %w", err)
	}

	// Release the claim so the task is no longer held by any agent.
	_, bound := queuecontract.AcquisitionFromContext(ctx)
	if !bound {
		if err := s.claimer.Release(ctx, leaseToken); err != nil {
			return fmt.Errorf("release claim: %w", err)
		}
	}

	payload := map[string]any{
		"status":   eventStatus(taskevents.TaskEventCompleted),
		"summary":  summary,
		"duration": durationString(result.Duration),
		"output":   result.Output,
	}
	if result.WorkspaceResultRef != nil {
		payload["workspace_result_ref"] = result.WorkspaceResultRef
	}
	if result.Completion != nil && len(result.Completion.UnavailableGates) > 0 {
		payload["unavailable_gates"] = result.Completion.UnavailableGates
	}
	if result.WorkspaceResultRef == nil && result.Completion != nil && result.Completion.ResultAbsenceReason == executor.NoWorkspaceResult {
		payload["result_absence_reason"] = executor.NoWorkspaceResult
	}
	s.publish(ctx, leaseToken, taskevents.TaskEventCompleted, payload)
	return nil
}

// Fail marks the task as failed via the task-id-keyed lifecycle updater.
// (Previously this went through claimer.MarkFailed; the claimer is now a
// release-only capability and the failure surface lives on the updater, which
// the plugin lifecycle backend implements for real via task_fail.)
func (s *LocalTaskSource) Fail(ctx context.Context, leaseToken string, reason string) error {
	if err := localAcquisitionAdmission(ctx); err != nil {
		return err
	}
	if err := s.updater.FailTask(ctx, leaseToken, reason); err != nil {
		return err
	}
	s.publish(ctx, leaseToken, taskevents.TaskEventFailed, map[string]any{
		"status":  eventStatus(taskevents.TaskEventFailed),
		"summary": reason,
		"reason":  reason,
	})
	return nil
}

// Escalate creates an escalation record for the task. The escalation event's
// Reason is used as the question text, and the TargetEngine (if set) is passed
// as an option.
func (s *LocalTaskSource) Escalate(ctx context.Context, leaseToken string, evt executor.EscalationEvent) error {
	if err := localAcquisitionAdmission(ctx); err != nil {
		return err
	}
	question, options := EscalationQuestionOptions(evt)
	if sink, ok := s.updater.(interface {
		EscalateTask(context.Context, string, executor.EscalationEvent) error
	}); ok {
		evt.Question, evt.Options = question, options
		if err := sink.EscalateTask(ctx, leaseToken, evt); err != nil {
			return err
		}
		s.publish(ctx, leaseToken, taskevents.TaskEventEscalated, map[string]any{"status": eventStatus(taskevents.TaskEventEscalated), "summary": question, "reason": evt.Reason})
		return nil
	}

	if _, ok := queuecontract.AcquisitionFromContext(ctx); ok {
		return errors.New("atomic acquisition escalation unavailable")
	}
	if err := s.updater.PauseTask(ctx, leaseToken); err != nil {
		return fmt.Errorf("pause task: %w", err)
	}
	// Record worktree_path for human inspection and resume tooling. core/worker
	// preserves the workspace on every terminal escalation: gate rejection,
	// budget exhaustion, unavailable evaluation, and state handlers. Local
	// redispatch provisions a fresh workspace rather than re-entering this path.
	worktreePath := evt.Metadata["worktree_path"]
	if err := s.escalation.CreateEscalation(ctx, leaseToken, question, options, "", evt.Metadata, "", worktreePath); err != nil {
		return fmt.Errorf("create escalation: %w", err)
	}
	if err := s.claimer.Release(ctx, leaseToken); err != nil {
		return fmt.Errorf("release claim after escalation: %w", err)
	}
	s.publish(ctx, leaseToken, taskevents.TaskEventEscalated, map[string]any{
		"status":  eventStatus(taskevents.TaskEventEscalated),
		"summary": question,
		"reason":  evt.Reason,
	})
	return nil
}

// EscalationQuestionOptions derives the human prompt without mutating the event.
// Live delivery and recovery share the same default wording and option order.
func EscalationQuestionOptions(evt executor.EscalationEvent) (string, []string) {
	question := evt.Question
	if question == "" {
		question = fmt.Sprintf("Escalation: %s (revisions %d/%d)", evt.Reason, evt.RevisionCount, evt.RevisionBudget)
	}

	options := append([]string{}, evt.Options...)
	if len(options) == 0 && evt.TargetEngine != "" {
		options = append(options, fmt.Sprintf("reassign to %s", evt.TargetEngine))
	}
	if !containsOption(options, "investigate manually") {
		options = append(options, "investigate manually")
	}

	return question, options
}

func containsOption(options []string, want string) bool {
	for _, option := range options {
		if option == want {
			return true
		}
	}
	return false
}

func (s *LocalTaskSource) publish(ctx context.Context, taskID, eventType string, payload map[string]any) {
	if s == nil || s.publisher == nil || taskID == "" || eventType == "" {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	_ = s.publisher.Publish(ctx, taskevents.Event{
		TaskID:    taskID,
		Type:      eventType,
		Timestamp: &now,
		Payload:   raw,
	})
}

func durationString(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return d.String()
}
