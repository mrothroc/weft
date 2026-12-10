package e2eutil

import (
	"encoding/json"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
)

// GateEvaluation is a public audit record and its durable receipt metadata.
type GateEvaluation struct {
	executor.GateEvaluationRecord
	ProgressID string `json:"progress_id"`
	LoggedAt   string `json:"logged_at"`
}

// ReadGateEvaluations collects the public history in returned chronological order.
// The caller retains its fixture's binary, project root and transport selection.
// Unavailable/error/malformed responses must never masquerade as an empty history.
func ReadGateEvaluations(taskID string, readPage func(offset int) ([]byte, error)) ([]GateEvaluation, error) {
	records := make([]GateEvaluation, 0)
	seen := map[string]bool{}
	for offset := 0; ; {
		raw, err := readPage(offset)
		if err != nil {
			return nil, err
		}
		var page struct {
			Action     string           `json:"action"`
			Success    bool             `json:"success"`
			TaskID     string           `json:"task_id"`
			Status     string           `json:"status"`
			Reason     string           `json:"reason"`
			Count      int              `json:"count"`
			Total      *int             `json:"total_count"`
			Rows       []GateEvaluation `json:"gate_evaluations"`
			Pagination *struct {
				Limit    int  `json:"limit"`
				Offset   int  `json:"offset"`
				Returned int  `json:"returned"`
				HasMore  bool `json:"has_more"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("decode gate evaluations: %w", err)
		}
		if page.Action != "list_gate_evaluations" || !page.Success || page.TaskID != taskID {
			return nil, fmt.Errorf("invalid gate evaluation response: %s", raw)
		}
		if page.Status != "ok" && page.Status != "empty" {
			return nil, fmt.Errorf("gate recording %s: %s", page.Status, page.Reason)
		}
		pg := page.Pagination
		if pg == nil || page.Total == nil || page.Rows == nil || pg.Offset != offset || pg.Limit <= 0 || page.Count != len(page.Rows) || pg.Returned != page.Count || page.Count > pg.Limit {
			return nil, fmt.Errorf("invalid gate evaluation pagination: %s", raw)
		}
		if *page.Total < offset+page.Count || (page.Status == "empty") != (*page.Total == 0) || pg.HasMore != (offset+page.Count < *page.Total) || (pg.HasMore && page.Count == 0) {
			return nil, fmt.Errorf("inconsistent gate evaluation page: %s", raw)
		}
		for _, row := range page.Rows {
			if row.ProgressID == "" || seen[row.ProgressID] || row.GateName == "" {
				return nil, fmt.Errorf("invalid or duplicate gate evaluation receipt: %+v", row)
			}
			if _, err := time.Parse(time.RFC3339Nano, row.LoggedAt); err != nil {
				return nil, fmt.Errorf("gate evaluation receipt timestamp: %w", err)
			}
			seen[row.ProgressID] = true
		}
		records = append(records, page.Rows...)
		if !pg.HasMore {
			return records, nil
		}
		offset += page.Count
	}
}

// ReadGateEvaluationsMCP uses the first tool-content block (the second is freshness).
func ReadGateEvaluationsMCP(session *MCPSession, taskID string) ([]GateEvaluation, error) {
	return ReadGateEvaluations(taskID, func(offset int) ([]byte, error) {
		response := session.TryCallTool("tasks", map[string]any{"action": "list_gate_evaluations", "task_id": taskID, "limit": 200, "offset": offset})
		if response.Error != nil {
			return nil, fmt.Errorf("gate evaluation RPC: %s", response.Error)
		}
		var result ToolResult
		if err := json.Unmarshal(response.Result, &result); err != nil {
			return nil, err
		}
		if result.IsError || len(result.Content) == 0 {
			return nil, fmt.Errorf("gate evaluation tool error: %s", response.Result)
		}
		return []byte(result.Content[0].Text), nil
	})
}
