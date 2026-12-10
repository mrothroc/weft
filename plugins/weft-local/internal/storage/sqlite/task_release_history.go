package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	"wefthq.dev/weft/plugins/weft-local/internal/taskworkflow"
)

type taskReleaseReader struct{ q querier }

func (r taskReleaseReader) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	return getRelease(ctx, r.q, id)
}

func taskWorkflow(ctx context.Context, q querier, root, projectID string) (*process.ProcessDefinition, error) {
	project, err := getProject(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	name := project.ProcessName
	if name == "" {
		name = model.TaskProcessName
	}
	provider, err := taskworkflow.BundledProvider()
	if err != nil {
		return nil, err
	}
	return taskworkflow.Load(ctx, root, name, provider)
}

func checkTaskCreationStatus(ctx context.Context, q querier, root string, p model.CreateTask) error {
	switch model.TaskStatus(p.Status) {
	case model.TaskStatusCompleted:
		return &taskpolicy.HistoricalCompletionRequiredError{Status: p.Status}
	case model.TaskStatusClaimed, model.TaskStatusInProgress:
		return fmt.Errorf("create a task before claiming or starting it: %w", model.ErrInvalid)
	}
	if p.Status == "" {
		return nil
	}
	def, err := taskWorkflow(ctx, q, root, p.ProjectID)
	if err != nil {
		return err
	}
	if taskworkflow.IsSuccess(def, p.Status) {
		return &taskpolicy.HistoricalCompletionRequiredError{Status: p.Status}
	}
	roles, err := taskworkflow.StateIntents(def)
	if err != nil {
		return err
	}
	if role := roles[p.Status]; role == model.TaskStatusClaimed || role == model.TaskStatusInProgress {
		return fmt.Errorf("create a task before claiming or starting it: %w", model.ErrInvalid)
	}
	return nil
}

func planTaskReleaseHistory(ctx context.Context, q querier, root string, current *model.Task, merged mergedTaskFields, patch taskLifecyclePatch, tx *txStore) (*taskaudit.ActionAudit, error) {
	intent := patch.audit.Release
	if intent.Approval != (taskaudit.ApprovalPair{}) {
		approval, err := taskpolicy.NormalizeReleaseClaimApproval(intent.Approval)
		if err != nil {
			return nil, err
		}
		intent.Approval = approval
	}
	if intent.RunEntry != "" {
		return planDispatchWorkEntry(ctx, q, current, merged, intent)
	}
	statusChanged := current.Status != merged.status
	claimChanged := strings.TrimSpace(merged.claimedBy) != "" &&
		(merged.claimedBy != current.ClaimedBy || !claimTimesEqual(current.ClaimedAt, merged.claimedAt))
	if !statusChanged && !claimChanged && intent.From == "" && intent.Approval == (taskaudit.ApprovalPair{}) {
		return nil, nil
	}
	def, err := taskWorkflow(ctx, q, root, current.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("resolving workflow for task %s: %w", current.ID, err)
	}
	roles, err := taskworkflow.StateIntents(def)
	if err != nil {
		return nil, err
	}

	from, to := string(current.Status), string(merged.status)
	explicitEdge := intent.From != ""
	if explicitEdge {
		from, to = intent.From, intent.To
	}
	declared := process.NewStateMachine(def).IsLegalTransition(from, to) ||
		(explicitEdge && from == to && slices.Contains(def.Transitions[from], to))
	if explicitEdge && !declared {
		return nil, fmt.Errorf("workflow edge %q -> %q is no longer declared: %w", from, to, model.ErrInvalid)
	}

	role := roles[to]
	if role == "" {
		role = model.TaskStatus(to)
	}
	acquires := claimChanged || ((statusChanged || explicitEdge) && role == model.TaskStatusClaimed)
	entersWork := (statusChanged || explicitEdge) && role == model.TaskStatusInProgress
	effectiveRelease := strings.TrimSpace(merged.releaseID)
	isCompletion := statusChanged && (merged.status == model.TaskStatusCompleted || taskworkflow.IsSuccess(def, string(merged.status)))
	if isCompletion {
		if err := requireTaskReleaseHistory(ctx, q, current.ID, effectiveRelease); err != nil {
			return nil, err
		}
	}
	if intent.Approval != (taskaudit.ApprovalPair{}) && (!acquires && !entersWork) {
		return nil, fmt.Errorf("release claim waiver requires a claim or work transition: %w", model.ErrInvalid)
	}

	audit := taskaudit.ActionAudit{Version: 1, DesignApprovalChecked: isCompletion}
	if isCompletion || (declared && !patch.audit.SkipDesignEntryCheck && hasDesignPrecondition(def, from, to)) {
		if tx == nil {
			return nil, fmt.Errorf("design approval requires lifecycle transaction: %w", model.ErrInvalid)
		}
		audit.DesignApproval, err = taskDesignApproval(ctx, tx, current.ID, isCompletion)
		if err != nil {
			return nil, err
		}
	}
	switch {
	case acquires:
		audit.Event = taskaudit.ClaimEvent
	case entersWork && declared:
		audit.Event = taskaudit.WorkEvent
	case isCompletion:
		audit.Event = taskaudit.EndEvent
		audit.Run = patch.audit.RunCompletion
	case statusChanged && ((to == def.Initial && !entersWork) || merged.status == model.TaskStatusCancelled):
		var prior string
		err := q.QueryRowContext(ctx, `SELECT json_extract(action_audit, '$.event') FROM task_status_log
			WHERE task_id = ? AND lifecycle_seq IS NOT NULL AND json_extract(action_audit, '$.event') IS NOT NULL
			ORDER BY lifecycle_seq DESC LIMIT 1`, current.ID).Scan(&prior)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("reading open claim event: %w", err)
		}
		if prior != "" && prior != taskaudit.EndEvent {
			audit.Event = taskaudit.EndEvent
		}
	}
	if acquires || entersWork {
		subject := *current
		subject.ReleaseID = effectiveRelease
		status, err := taskpolicy.ObserveReleaseInProgress(ctx, &subject, taskReleaseReader{q})
		outcome := "passed"
		switch {
		case err != nil:
			var mismatch *taskpolicy.ReleaseStateMismatch
			if intent.Approval == (taskaudit.ApprovalPair{}) || !errors.As(err, &mismatch) {
				return nil, err
			}
			outcome = "waived"
			audit.Approvals = intent.Approval.Entry("claim_waiver")
		case effectiveRelease == "":
			outcome = "unassigned"
		}
		audit.ReleaseCheck = &taskaudit.ReleaseCheck{ReleaseID: effectiveRelease, Status: status, Outcome: outcome, From: from, To: to}
	}
	if audit.Event == "" && audit.ReleaseCheck == nil && audit.DesignApproval == nil {
		return nil, nil
	}
	return &audit, nil
}

// planDispatchWorkEntry records the owner-admitted start independently of
// workflow projections. The runtime still applies its declared stage edges.
func planDispatchWorkEntry(ctx context.Context, q querier, current *model.Task, merged mergedTaskFields, intent storage.ReleaseLifecycleIntent) (*taskaudit.ActionAudit, error) {
	releaseID := strings.TrimSpace(current.ReleaseID)
	if strings.TrimSpace(current.ClaimedBy) == "" || current.Status != merged.status ||
		current.ClaimedBy != merged.claimedBy || !claimTimesEqual(current.ClaimedAt, merged.claimedAt) ||
		releaseID != strings.TrimSpace(merged.releaseID) || intent.From != "" || intent.To != "" ||
		intent.Approval != (taskaudit.ApprovalPair{}) {
		return nil, fmt.Errorf("dispatch work entry requires an existing claim: %w", model.ErrInvalid)
	}
	subject := *current
	subject.ReleaseID = releaseID
	status, err := taskpolicy.ObserveReleaseInProgress(ctx, &subject, taskReleaseReader{q})
	if err != nil {
		return nil, err
	}
	var prior bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM task_status_log
		WHERE task_id = ? AND lifecycle_seq > coalesce((
			SELECT max(lifecycle_seq) FROM task_status_log
			WHERE task_id = ? AND json_extract(action_audit, '$.event') IN ('claim', 'claim_end')
		), 0)
		AND json_extract(action_audit, '$.run_entry') = ?
		AND json_extract(action_audit, '$.release_check.release_id') = ?
	)`, current.ID, current.ID, intent.RunEntry, releaseID).Scan(&prior)
	if err != nil || prior {
		return nil, err
	}
	outcome := "passed"
	if releaseID == "" {
		outcome = "unassigned"
	}
	return &taskaudit.ActionAudit{
		Version: 1, Event: taskaudit.WorkEvent, RunEntry: intent.RunEntry, ClaimedFrom: string(intent.ClaimedFrom),
		ReleaseCheck: &taskaudit.ReleaseCheck{ReleaseID: releaseID, Status: status, Outcome: outcome},
	}, nil
}

func claimTimesEqual(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Equal(*right)
}

func requireTaskReleaseHistory(ctx context.Context, q querier, id, releaseID string) error {
	rows, err := q.QueryContext(ctx, `SELECT action_audit FROM task_status_log
		WHERE task_id = ? AND lifecycle_seq IS NOT NULL ORDER BY lifecycle_seq DESC`, id)
	if err != nil {
		return fmt.Errorf("reading release check evidence: %w", err)
	}
	defer func() { _ = rows.Close() }()
	checked := false
	for rows.Next() {
		var payload string
		var event taskaudit.ActionAudit
		if err := rows.Scan(&payload); err != nil {
			return fmt.Errorf("reading release check event: %w", err)
		}
		if err := json.Unmarshal([]byte(payload), &event); err != nil || event.Version != 1 {
			return fmt.Errorf("invalid release check event for task %s", id)
		}
		switch event.Event {
		case taskaudit.ClaimEvent:
			if checked {
				return nil
			}
			return &taskpolicy.ReleaseCheckRequiredError{TaskID: id}
		case taskaudit.EndEvent:
			return &taskpolicy.ReleaseCheckRequiredError{TaskID: id}
		case taskaudit.GrandfatherEvent:
			if event.LegacyClaimEvidence != nil && *event.LegacyClaimEvidence &&
				event.ReleaseCheck != nil && (checked || event.ReleaseCheck.ReleaseID == releaseID) {
				return nil
			}
		case taskaudit.WorkEvent:
			if event.ReleaseCheck == nil {
				return fmt.Errorf("missing release check in work event for task %s", id)
			}
			if event.ReleaseCheck.ReleaseID == releaseID && slices.Contains([]string{"passed", "unassigned", "waived"}, event.ReleaseCheck.Outcome) {
				checked = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading release check evidence: %w", err)
	}
	return &taskpolicy.ReleaseCheckRequiredError{TaskID: id}
}

func writeTaskReleaseHistory(ctx context.Context, q querier, current, updated *model.Task, audit storage.TaskLifecycleAudit, event taskaudit.ActionAudit) error {
	id, err := model.GenerateID()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	actor, reason := audit.ChangedBy, event.Event
	if actor == "" {
		actor = current.ClaimedBy
	}
	if actor == "" {
		actor = updated.ClaimedBy
	}
	if actor == "" {
		actor = model.SystemAgentID
	}
	if audit.ChangeReason != nil {
		reason = *audit.ChangeReason
	}
	lifecycleEvent := event.Event != taskaudit.ReleaseAdditionEvent
	stamp := updated.UpdatedAt
	if !lifecycleEvent {
		stamp = time.Now()
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO task_status_log
		(id, task_id, from_status, to_status, changed_by, changed_at, reason, lifecycle_seq, action_audit)
		VALUES (?, ?, ?, ?, ?, ?, ?,
		    (SELECT CASE WHEN ? THEN coalesce(max(lifecycle_seq), 0) + 1 END FROM task_status_log WHERE task_id = ? AND lifecycle_seq IS NOT NULL), ?)`,
		id, current.ID, current.Status, updated.Status, actor, formatTime(stamp), reason, lifecycleEvent, current.ID, string(payload)); err != nil {
		return fmt.Errorf("recording task release history: %w", err)
	}
	if audit.StatusHistoryRecorded != nil {
		*audit.StatusHistoryRecorded = true
	}
	return nil
}
