package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

func hasDesignPrecondition(def *process.ProcessDefinition, from, to string) bool {
	return slices.ContainsFunc(def.Preconditions, func(binding process.PreconditionBinding) bool {
		return binding.From == from && binding.To == to && binding.Check == designapproval.RequiredCheckName
	})
}

func taskDesignApproval(ctx context.Context, tx *txStore, taskID string, completion bool) (*taskaudit.DesignApproval, error) {
	approval, err := designapproval.EvaluateRequired(ctx, tx, designapproval.PortsFromStore(tx), taskID)
	if err != nil {
		return nil, err
	}
	if !approval.ApprovalValid {
		if completion {
			return &taskaudit.DesignApproval{Source: taskaudit.DesignApprovalNotRequired}, nil
		}
		return nil, nil
	}
	audit := &taskaudit.DesignApproval{
		Source: approval.ApprovalSource, ContentSHA: approval.DesignRevision.ContentSHA, DesignUpdatedAt: approval.DesignRevision.DesignUpdatedAt,
	}
	switch {
	case approval.OperatorOverride != nil:
		audit.DesignID, audit.ReceiptID = approval.OperatorOverride.DesignID, approval.OperatorOverride.ID
	case approval.Attestation != nil:
		audit.DesignID, audit.ReceiptID = approval.Attestation.DesignID, approval.Attestation.ID
	case approval.LegacyGrandfather != nil:
		audit.DesignID, audit.ReceiptID = approval.LegacyGrandfather.DesignID, approval.LegacyGrandfather.LegacyReviewID
	default:
		return nil, errors.New("resolved design approval has no receipt")
	}
	return audit, nil
}

func (s *SQLiteStore) GetTaskDesignCompletion(ctx context.Context, taskID string) (*taskaudit.DesignApproval, error) {
	return getTaskDesignCompletion(ctx, s.db, taskID)
}

func (t *txStore) GetTaskDesignCompletion(ctx context.Context, taskID string) (*taskaudit.DesignApproval, error) {
	return getTaskDesignCompletion(ctx, t.tx, taskID)
}

func getTaskDesignCompletion(ctx context.Context, q querier, taskID string) (*taskaudit.DesignApproval, error) {
	var payload string
	err := q.QueryRowContext(ctx, `SELECT action_audit FROM task_status_log
		WHERE task_id=? AND to_status='completed' AND lifecycle_seq IS NOT NULL
		ORDER BY lifecycle_seq DESC LIMIT 1`, taskID).Scan(&payload)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("reading task completion audit: %w", err)
	}
	if err == nil {
		var audit taskaudit.ActionAudit
		if err := json.Unmarshal([]byte(payload), &audit); err != nil {
			return nil, fmt.Errorf("decoding task completion audit: %w", err)
		}
		if audit.Version != 1 {
			return nil, fmt.Errorf("unsupported task completion audit version %d", audit.Version)
		}
		if audit.DesignApprovalChecked && audit.DesignApproval == nil {
			return nil, errors.New("task completion audit is missing its design approval evidence")
		}
		if audit.DesignApproval != nil {
			if err := designapproval.ValidateLifecycleAudit(audit.DesignApproval); err != nil {
				return nil, err
			}
			return audit.DesignApproval, nil
		}
	}
	var required bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_status_log
		WHERE task_id=? AND to_status='needs_design' AND `+lifecycleHistoryPredicate+`)`, taskID).Scan(&required)
	if err != nil || !required {
		return nil, err
	}
	return &taskaudit.DesignApproval{Source: taskaudit.DesignApprovalLegacyUnverified}, nil
}
