package weftlocal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

type queueReadParams struct {
	Action      string  `json:"action"`
	ProjectID   *string `json:"project_id,omitempty"`
	AllProjects bool    `json:"all_projects,omitempty"`
	TaskID      *string `json:"task_id,omitempty"`
	State       *string `json:"state,omitempty"`
	Limit       *int    `json:"limit,omitempty"`
	Offset      int     `json:"offset,omitempty"`
}

type queueReadItem struct {
	RunIdentityReason string     `json:"run_identity_reason,omitempty"`
	RunIdentityRemedy string     `json:"run_identity_remedy,omitempty"`
	QueueID           string     `json:"queue_id"`
	TaskID            string     `json:"task_id"`
	State             string     `json:"state"`
	TerminalKind      *string    `json:"terminal_kind"`
	LeaseHolder       *string    `json:"lease_holder"`
	EnqueuedAt        time.Time  `json:"enqueued_at"`
	LeasedAt          *time.Time `json:"leased_at"`
	LeaseExpiresAt    *time.Time `json:"lease_expires_at"`
	TerminalAt        *time.Time `json:"terminal_at"`
}

func (p *Plugin) registerQueueReadHandler() {
	registerHandler(p, "tasks", "list_queue", "queue", func(ctx context.Context, req queueReadParams) (HandlerResult, error) {
		resolved, err := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
		if err != nil {
			if resolved.Code == scope.InvalidCode {
				return HandlerResult{}, invalidParams("%s", resolved.Message)
			}
			return HandlerResult{}, err
		}
		limit := mcp.DefaultLimit
		if req.Limit != nil {
			limit = *req.Limit
		}
		pg := parsePagination(limit, req.Offset)
		taskID, state := "", ""
		if req.TaskID != nil {
			taskID = *req.TaskID
		}
		if req.State != nil {
			state = *req.State
		}
		var statuses []string
		switch state {
		case "queued":
			statuses = []string{"pending"}
		case "leased":
			statuses = []string{"leased"}
		case "terminal":
			statuses = []string{"completed", "failed"}
		}
		reader, ok := p.store.(storage.QueueReader)
		if !ok {
			return HandlerResult{}, queueReadUnavailable()
		}
		rows, err := reader.ListQueueRows(ctx, storage.QueueReadFilter{ProjectIDs: resolvedProjects(resolved), TaskID: taskID, Statuses: statuses, Limit: pg.Limit + 1, Offset: pg.Offset})
		if err != nil {
			var dataErr *storage.QueueReadDataError
			if errors.As(err, &dataErr) {
				return HandlerResult{}, &ProtocolError{Code: "INTERNAL", Message: dataErr.Error()}
			}
			return HandlerResult{}, err
		}
		items := make([]queueReadItem, 0, len(rows))
		for _, row := range rows {
			item := queueReadItem{QueueID: row.ID, TaskID: row.TaskID, LeaseHolder: row.LeasedBy, EnqueuedAt: row.CreatedAt, LeasedAt: row.LeasedAt, LeaseExpiresAt: row.LeaseExpiresAt, TerminalAt: row.TerminalAt}
			switch row.Status {
			case "pending":
				item.State = "queued"
			case "leased":
				item.State = "leased"
			case "completed", "failed":
				item.State = "terminal"
				kind := row.Status
				item.TerminalKind = &kind
			default:
				return HandlerResult{}, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("queue row %s: unknown stored status %q", row.ID, row.Status)}
			}
			if row.RunIdentityReason != "" {
				item.RunIdentityReason = row.RunIdentityReason
				item.RunIdentityRemedy = "review the retained row and issue a new dispatch"
			}
			items = append(items, item)
		}
		// Pointer values preserve explicitly empty filter echoes; ordinary list
		// helpers otherwise omit empty strings. No field is inferred from task state.
		return scopedPage(p, items, nil, pg, resolved, map[string]any{"task_id": &taskID, "state": &state})
	}, func(req queueReadParams) error {
		if req.Limit != nil && (*req.Limit < 1 || *req.Limit > mcp.MaxLimit) {
			return invalidParams("limit must be between 1 and %d", mcp.MaxLimit)
		}
		if req.Offset < 0 {
			return invalidParams("offset must be nonnegative")
		}
		if req.TaskID != nil && isBlank(*req.TaskID) {
			return invalidParams("task_id must not be blank")
		}
		if req.State != nil && *req.State != "queued" && *req.State != "leased" && *req.State != "terminal" {
			return invalidParams("state must be queued, leased or terminal")
		}
		return nil
	})
}

func queueReadUnavailable() error {
	return &ProtocolError{Code: "UNAVAILABLE", Message: "queue inspection unavailable: active storage does not support tasks list_queue"}
}

func (l *lazyStore) ListQueueRows(ctx context.Context, f storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	reader, ok := s.(storage.QueueReader)
	if !ok {
		return nil, queueReadUnavailable()
	}
	return reader.ListQueueRows(ctx, f)
}
