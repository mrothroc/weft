package weftlocal

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

type statusHistoryParams struct {
	Action string `json:"action"`
	ID     string `json:"id,omitempty"`
	TaskID string `json:"task_id,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

func (req statusHistoryParams) effectiveTaskID() string {
	return coalesceID(req.TaskID, req.ID)
}

type statusHistoryEntry struct {
	EventKind                 string                            `json:"event_kind,omitempty"`
	Operation                 string                            `json:"operation,omitempty"`
	FromReleaseID             *string                           `json:"from_release_id,omitempty"`
	ReleaseID                 string                            `json:"release_id,omitempty"`
	ReleaseAdditionApprovedBy string                            `json:"release_addition_approved_by,omitempty"`
	ReleaseAdditionReason     string                            `json:"release_addition_reason,omitempty"`
	TaskID                    string                            `json:"task_id"`
	OldStatus                 string                            `json:"old_status"`
	NewStatus                 string                            `json:"new_status"`
	ChangedAt                 string                            `json:"changed_at"`
	ChangedBy                 string                            `json:"changed_by"`
	ChangeReason              string                            `json:"change_reason"`
	Approvals                 map[string]taskaudit.ApprovalPair `json:"approvals,omitempty"`
	ReleaseCheck              *taskaudit.ReleaseCheck           `json:"release_check,omitempty"`
	DesignApproval            *taskaudit.DesignApproval         `json:"design_approval,omitempty"`
	LifecycleEvent            string                            `json:"lifecycle_event,omitempty"`
	LegacySource              string                            `json:"legacy_source,omitempty"`
}

type statusHistoryPagination struct {
	Limit    int  `json:"limit"`
	Offset   int  `json:"offset"`
	Returned int  `json:"returned"`
	HasMore  bool `json:"has_more"`
}

func historyPagination(page mcp.PaginationInfo) statusHistoryPagination {
	return statusHistoryPagination{Limit: page.Limit, Offset: page.Offset, Returned: page.Count, HasMore: page.HasMore}
}

type statusHistoryResponse[T any] struct {
	Action     string                  `json:"action"`
	Success    bool                    `json:"success"`
	TaskID     string                  `json:"task_id"`
	History    []T                     `json:"history"`
	Count      int                     `json:"count"`
	Pagination statusHistoryPagination `json:"pagination"`
}

func (p *Plugin) registerTaskStatusHistoryHandler() {
	registerHandler(p, "tasks", "list_status_history", "status_history", func(ctx context.Context, req statusHistoryParams) (HandlerResult, error) {
		pg := parsePagination(req.Limit, req.Offset)
		taskID := req.effectiveTaskID()
		transitions, err := p.services.entity.Tasks.ListTaskStatusHistory(ctx, storage.StatusLogFilter{
			TaskID:     taskID,
			Limit:      pg.Limit + 1,
			Offset:     pg.Offset,
			Descending: true,
		})
		if err != nil {
			return HandlerResult{}, err
		}

		history := make([]statusHistoryEntry, 0, len(transitions))
		for _, transition := range transitions {
			entry := statusHistoryEntry{
				TaskID:       transition.TaskID,
				OldStatus:    transition.FromStatus,
				NewStatus:    transition.ToStatus,
				ChangedAt:    timefmt.Format(transition.ChangedAt),
				ChangedBy:    transition.ChangedBy,
				ChangeReason: transition.Reason,
			}
			if audit := transition.ActionAudit; audit != nil {
				entry.Approvals = audit.Approvals
				entry.ReleaseCheck = audit.ReleaseCheck
				if audit.DesignApproval != nil && audit.DesignApproval.Source != taskaudit.DesignApprovalNotRequired {
					entry.DesignApproval = audit.DesignApproval
				}
				if addition := audit.ReleaseAddition; audit.Event == taskaudit.ReleaseAdditionEvent && addition != nil {
					entry.EventKind = audit.Event
					entry.Operation = addition.Operation
					entry.FromReleaseID = &addition.FromReleaseID
					entry.ReleaseID = addition.ReleaseID
					pair := audit.Approvals[taskaudit.ReleaseAdditionPurpose]
					entry.ReleaseAdditionApprovedBy, entry.ReleaseAdditionReason = pair.ApprovedBy, pair.Reason
				} else {
					entry.LifecycleEvent = audit.Event
				}
				entry.LegacySource = audit.LegacySource
			}
			history = append(history, entry)
		}

		return packListPage(p, history, pg, func(_ []statusHistoryEntry, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
			return result(statusHistoryResponse[json.RawMessage]{
				Action:     "list_status_history",
				Success:    true,
				TaskID:     taskID,
				History:    page.Items,
				Count:      page.Pagination.Count,
				Pagination: historyPagination(page.Pagination),
			})
		})
	}, func(req statusHistoryParams) error {
		// task_id is schema-required and enforced once at dispatch
		// (refuseMissingRequiredFields); only the range rule the schema cannot
		// express lives here.
		if req.Offset < 0 {
			return invalidParams("pagination start index must be non-negative")
		}
		return nil
	})
}
