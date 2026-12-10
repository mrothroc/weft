package weftlocal

import (
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

type taskWSJFParams struct {
	WSJFUserValue       json.RawMessage `json:"wsjf_user_value,omitempty"`
	WSJFTimeCriticality json.RawMessage `json:"wsjf_time_criticality,omitempty"`
	WSJFRiskReduction   json.RawMessage `json:"wsjf_risk_reduction,omitempty"`
	WSJFJobSize         json.RawMessage `json:"wsjf_job_size,omitempty"`
}

func (p taskWSJFParams) edit(agent string, clear bool) (service.TaskWSJFEdit, error) {
	edit := service.TaskWSJFEdit{AgentID: agent, Clear: clear}
	for _, factor := range []struct {
		name   string
		raw    json.RawMessage
		target **int
	}{
		{"wsjf_user_value", p.WSJFUserValue, &edit.UserValue},
		{"wsjf_time_criticality", p.WSJFTimeCriticality, &edit.TimeCriticality},
		{"wsjf_risk_reduction", p.WSJFRiskReduction, &edit.RiskReduction},
		{"wsjf_job_size", p.WSJFJobSize, &edit.JobSize},
	} {
		if len(factor.raw) != 0 {
			n, err := model.ParseWSJFFactor(factor.name, factor.raw)
			if err != nil {
				return edit, err
			}
			*factor.target = &n
		}
	}
	return edit, nil
}

func taskWSJFStatus(score *model.TaskWSJF) string {
	if score == nil {
		return "unscored"
	}
	return "scored"
}

type taskListWSJFRow struct {
	taskReadRecord
	WSJFStatus string `json:"wsjf_status"`
}

func taskWSJFListRows(tasks []model.Task) []taskListWSJFRow {
	rows := make([]taskListWSJFRow, len(tasks))
	for i, task := range tasks {
		rows[i] = taskListWSJFRow{taskReadRecord: taskForRead(task), WSJFStatus: taskWSJFStatus(task.TaskWSJF)}
	}
	return rows
}

func validateTaskOrder(order string) error {
	switch order {
	case "", "created_at", "wsjf":
		return nil
	default:
		return fmt.Errorf("order_by must be created_at or wsjf: %w", model.ErrInvalid)
	}
}

type releaseWithTaskScores struct {
	*model.Release
	TaskScores []taskScoreRow `json:"task_scores"`
}

type taskScoreRow struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	*model.TaskWSJF
	WSJF       string `json:"wsjf,omitempty"`
	WSJFStatus string `json:"wsjf_status"`
}

func releaseTaskScores(tasks []model.Task) []taskScoreRow {
	rows := make([]taskScoreRow, len(tasks))
	for i, task := range tasks {
		rows[i] = taskScoreRow{TaskID: task.ID, Title: task.Title, TaskWSJF: task.TaskWSJF,
			WSJF: task.WSJF, WSJFStatus: taskWSJFStatus(task.TaskWSJF)}
	}
	return rows
}
