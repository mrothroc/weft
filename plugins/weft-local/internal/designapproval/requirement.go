package designapproval

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/timefmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// RequiredCheckName is the workflow precondition that asks EvaluateRequired's
// question. The registration and the storage writer's edge match both use it,
// so a rename cannot silently drop the writer's in-transaction check.
const RequiredCheckName = "approved_design_if_required"

// EvaluateRequired returns the evidence that satisfied implementation entry.
// A zero result means the task did not enter the design path.
func EvaluateRequired(ctx context.Context, history storage.StatusLogStore, ports Ports, taskID string) (Resolution, error) {
	if history == nil {
		return Resolution{}, fmt.Errorf("task %s requires design-history check but status log store is unavailable; design-approval enforcement cannot run: %w", taskID, model.ErrInvalid)
	}
	transitions, err := history.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskID})
	if err != nil {
		return Resolution{}, fmt.Errorf("checking design history: %w", err)
	}
	var enteredDesign, auditedClear bool
	for _, transition := range transitions {
		enteredDesign = enteredDesign || transition.ToStatus == string(model.TaskStatusNeedsDesign)
		auditedClear = auditedClear || isRecordedDesignClear(transition)
	}
	if !enteredDesign {
		return Resolution{}, nil
	}
	if ports.Reviews == nil {
		return Resolution{}, fmt.Errorf("task %s requires approved design but review result store is unavailable: %w", taskID, model.ErrInvalid)
	}
	approval, err := ResolveCurrent(ctx, ports, taskID)
	if err != nil {
		return Resolution{}, fmt.Errorf("checking design approval evidence: %w", err)
	}
	if approval.ApprovalValid {
		return approval, nil
	}

	clearExplanation := ""
	if auditedClear {
		clearExplanation = "an audited design clear (design_cleared_by + design_cleared_reason) is recorded. It authorises a handoff, not a missing design, and does not satisfy " + RequiredCheckName + ". "
	}
	return approval, fmt.Errorf("task %s entered the design path but has no approved design review or valid operator override (approval_source=%s rule=%s); %s%s: %w",
		taskID, approval.ApprovalSource, approval.Rule, clearExplanation, Guidance(taskID, "<design-id>"), model.ErrInvalid)
}

func isRecordedDesignClear(t model.StatusTransition) bool {
	if strings.TrimSpace(t.ChangedBy) == "" {
		return false
	}
	if t.FromStatus == string(model.TaskStatusNeedsDesign) && t.ToStatus == string(model.TaskStatusTodo) {
		reason, ok := strings.CutPrefix(t.Reason, taskaudit.DesignClearReasonPrefix)
		return ok && strings.TrimSpace(reason) != ""
	}
	if t.ToStatus == string(model.TaskStatusClaimed) {
		handoff, ok := strings.CutPrefix(t.Reason, taskaudit.DesignHandoffReasonPrefix)
		if !ok {
			return false
		}
		actor, reason, ok := strings.Cut(handoff, taskaudit.HandoffActorReasonSeparator)
		return ok && strings.TrimSpace(actor) != "" && strings.TrimSpace(reason) != ""
	}
	return false
}

func ValidateLifecycleAudit(approval *taskaudit.DesignApproval) error {
	switch approval.Source {
	case taskaudit.DesignApprovalNotRequired:
		if approval.ReceiptID == "" && approval.DesignID == "" && approval.ContentSHA == "" && approval.DesignUpdatedAt == "" {
			return nil
		}
	case model.DesignApprovalOperatorOverride, model.DesignApprovalAttestation, model.DesignApprovalGrandfathered:
		hash, err := hex.DecodeString(approval.ContentSHA)
		stamp, stampErr := timefmt.Parse(approval.DesignUpdatedAt)
		if strings.TrimSpace(approval.ReceiptID) != "" && strings.TrimSpace(approval.DesignID) != "" &&
			err == nil && len(hash) == 32 && stampErr == nil && timefmt.Format(stamp) == approval.DesignUpdatedAt {
			return nil
		}
	}
	return fmt.Errorf("invalid task completion design approval (%s): %w", approval.Source, model.ErrInvalid)
}
