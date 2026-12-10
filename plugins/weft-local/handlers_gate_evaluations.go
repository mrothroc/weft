package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type gateEvaluationsParams struct {
	Action string `json:"action"`
	ID     string `json:"id,omitempty"`
	TaskID string `json:"task_id,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

func (req gateEvaluationsParams) effectiveTaskID() string { return coalesceID(req.TaskID, req.ID) }

type gateEvaluationEntry struct {
	executor.GateEvaluationRecord
	ProgressID string `json:"progress_id"`
	LoggedAt   string `json:"logged_at"`
}
type gateEvaluationsResponse struct {
	Action          string                   `json:"action"`
	Success         bool                     `json:"success"`
	TaskID          string                   `json:"task_id"`
	Status          string                   `json:"status"`
	Reason          string                   `json:"reason,omitempty"`
	GateEvaluations []json.RawMessage        `json:"gate_evaluations"`
	Count           int                      `json:"count"`
	TotalCount      *int                     `json:"total_count"`
	Pagination      *statusHistoryPagination `json:"pagination"`
}

func (p *Plugin) registerTaskGateEvaluationsHandler() {
	registerHandler(p, "tasks", "list_gate_evaluations", "gate_evaluation", func(ctx context.Context, req gateEvaluationsParams) (HandlerResult, error) {
		taskID := req.effectiveTaskID()
		history, err := p.services.entity.Tasks.ListGateEvaluations(ctx, taskID)
		if err != nil {
			// The missing entity on a read is the task itself, not a gate
			// evaluation: name it so empty-vs-absent stays legible.
			if errors.Is(err, model.ErrNotFound) {
				return HandlerResult{}, &ProtocolError{Code: "NOT_FOUND", Message: fmt.Sprintf("task %s not found", taskID)}
			}
			return HandlerResult{}, err
		}
		pg := parsePagination(req.Limit, req.Offset)
		response := gateEvaluationsResponse{Action: "list_gate_evaluations", Success: true, TaskID: taskID, Status: "recording_unavailable", Reason: "audit_progress_not_configured"}
		var items []gateEvaluationEntry
		if history.Configured {
			total := len(history.Records)
			start := min(pg.Offset, total)
			end := start + min(pg.Limit+1, total-start)
			response.Status = "ok"
			if total == 0 {
				response.Status = "empty"
			}
			response.Reason = ""
			response.TotalCount = &total
			items = make([]gateEvaluationEntry, 0, end-start)
			for _, record := range history.Records[start:end] {
				items = append(items, gateEvaluationEntry{GateEvaluationRecord: record.GateEvaluationRecord, ProgressID: record.ProgressID, LoggedAt: timefmt.Format(record.LoggedAt)})
			}
		}
		return packListPage(p, items, pg, func(_ []gateEvaluationEntry, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
			response.GateEvaluations = page.Items
			response.Count = page.Pagination.Count
			if history.Configured {
				pagination := historyPagination(page.Pagination)
				response.Pagination = &pagination
			}
			return result(response)
		})
	}, func(req gateEvaluationsParams) error {
		// task_id is schema-required and enforced once at dispatch
		// (refuseMissingRequiredFields); only the range rule the schema cannot
		// express lives here.
		if req.Offset < 0 {
			return invalidParams("pagination start index must be non-negative")
		}
		return nil
	})
}
