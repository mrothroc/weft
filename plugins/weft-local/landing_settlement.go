package weftlocal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// landOwnerInput is the provider-owned task reference carried opaquely through
// the host as owner_input. The host never decodes it.
type landOwnerInput struct {
	TaskID string `json:"task_id"`
}

func landNamedTask(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var input landOwnerInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("owner_input: %w", err)
	}
	return strings.TrimSpace(input.TaskID), nil
}

// SettleLanding records a pinned landing against its existing completion.
// Task-only inputs retain the ordinary completion path. An unnamed result is a successful skip. A refused
// completion is never forced: the refusal is recorded in the task's progress
// log and returned as a flagged settlement so the queue can continue.
func (p *Plugin) SettleLanding(ctx context.Context, req wire.LandSettlementRequest, actor string) (wire.LandSettlementResponse, error) {
	response := wire.LandSettlementResponse{Scope: req.Scope, ItemKey: req.ItemKey, OperationID: req.OperationID}
	pin, err := service.DecodeLandReviewPin(req.OwnerInput)
	if err != nil || pin != nil {
		if pin != nil {
			response.Task = pin.TaskID
			response.AuditRef, err = p.services.entity.Tasks.RecordTaskLanding(ctx, req, *pin, actor)
			if err == nil {
				response.Disposition = "applied"
				return response, nil
			}
		}
		response.Disposition = "flagged"
		response.Reason = "flag-audit-unconfirmed"
		response.NextStep = "check the pinned approval, terminal binding and dependencies, then retry settlement for this operation"
		return response, nil
	}
	taskID, err := landNamedTask(req.OwnerInput)
	if err != nil {
		return response, err
	}
	if taskID == "" {
		response.Disposition = "skipped"
		response.Reason = "no-task-named"
		return response, nil
	}
	tasks := p.services.entity.Tasks
	task, err := tasks.Get(ctx, taskID)
	if err != nil || task == nil {
		return response, fmt.Errorf("named task %s: %w", taskID, err)
	}
	summary := fmt.Sprintf("landed %s: merge commit %s, verified tree %s", req.ItemKey, req.AppliedCommitOID, req.VerifiedTreeOID)
	if req.PolicyDigest != "" {
		summary += ", verification digest " + req.PolicyDigest
	}
	response.Task = taskID
	response.AuditRef = req.OperationID
	if err = p.completeLandedTask(ctx, tasks, taskID, actor, summary); err == nil {
		response.Disposition = "applied"
		return response, nil
	}
	// The task state is preserved. Record the exact refusal, merge commit and
	// operation key as a status-neutral progress entry so merged work never
	// silently stays in_progress.
	response.Disposition = "flagged"
	response.Reason = "completion-refused"
	response.NextStep = "resolve the refusal, then complete the task with the recorded land evidence"
	notes := fmt.Sprintf("landing completion refused: %v; merge commit %s; operation %s", err, req.AppliedCommitOID, req.OperationID)
	if _, progressErr := tasks.LogProgress(ctx, taskID, actor, 0, notes); progressErr != nil {
		response.Reason = "flag-audit-unconfirmed"
		response.NextStep = "the refusal could not be recorded in the task progress log; retry the flag audit"
		response.AuditRef = ""
	}
	return response, nil
}

// completeLandedTask drives the ordinary claim, work-entry and completion path.
// A completion refusal is returned to the caller, which flags it without forcing
// the task. The landing dependency recheck lives inside CompleteTo's landed
// command so a blocker added after work entry still refuses.
func (p *Plugin) completeLandedTask(ctx context.Context, tasks *service.TaskService, taskID, actor, summary string) error {
	task, err := tasks.Get(ctx, taskID)
	if err != nil {
		return err
	}
	// The active workflow decides which states a claim may start from (todo and
	// ready_for_implementation in weft-development); Claim refuses any other.
	if task.Status != model.TaskStatusClaimed && task.Status != model.TaskStatusInProgress {
		if task, err = tasks.Claim(ctx, taskID, actor); err != nil {
			return fmt.Errorf("claiming named task: %w", err)
		}
	}
	if task.Status == model.TaskStatusClaimed {
		if _, err = tasks.TransitionTask(ctx, taskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, ChangedBy: actor, Reason: "landing completion"}); err != nil {
			return fmt.Errorf("entering work: %w", err)
		}
	}
	_, err = tasks.CompleteTo(ctx, taskID, actor, summary, service.TaskCompletionCommand{Landed: true})
	return err
}
