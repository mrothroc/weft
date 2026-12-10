package sqlite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TaskTimestampRecovery points to the operator-reviewed, offline repair recipe.
const TaskTimestampRecovery = "docs/architecture/task-timestamp-isolation.md#recovery"

// TimestampParseError identifies the first invalid timestamp in a task row.
// No read-time normalization is performed; list reads also require canonical UTC.
type TimestampParseError struct {
	TaskID         string `json:"task_id"`
	Column         string `json:"column"`
	Value          string `json:"value"`
	ExpectedFormat string `json:"expected_format"`
}

func (e *TimestampParseError) Error() string {
	return fmt.Sprintf("task %s: cannot parse %s %q (want %s); recovery: %s", e.TaskID, e.Column, e.Value, e.ExpectedFormat, TaskTimestampRecovery)
}

func parseTaskTimestamp(id, column, value string, requireCanonical bool) (time.Time, error) {
	parsed, err := timefmt.Parse(value)
	if err != nil || (requireCanonical && timefmt.Format(parsed) != value) {
		return time.Time{}, &TimestampParseError{TaskID: id, Column: column, Value: value, ExpectedFormat: "RFC3339 with 9 fractional digits in UTC (YYYY-MM-DDTHH:MM:SS.000000000Z)"}
	}
	return parsed, nil
}

// TaskIsolationError accompanies readable rows, never replaces them. Other
// callers that reject non-nil errors remain fail-closed. Entries cover the whole
// filtered query, including rows outside the requested readable-row page.
type TaskIsolationError struct {
	IsolatedTasks []*TimestampParseError `json:"isolated_tasks"`
}

func (e *TaskIsolationError) Error() string {
	var message strings.Builder
	fmt.Fprintf(&message, "%d task(s) isolated", len(e.IsolatedTasks))
	for _, row := range e.IsolatedTasks {
		fmt.Fprintf(&message, "\n%s", row)
	}
	return message.String()
}

// scanTaskList scans the full filtered query so corruption cannot consume page
// slots or suppress has_more. Only the requested readable page is retained.
// Non-timestamp scan/query failures still abort rather than disguise data loss.
func scanTaskList(ctx context.Context, q querier, query string, args []any, limit, offset int) ([]model.Task, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	tasks := []model.Task{}
	isolation := &TaskIsolationError{}
	readable := 0
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			var timestamp *TimestampParseError
			if !errors.As(err, &timestamp) {
				return nil, fmt.Errorf("scanning task: %w", err)
			}
			isolation.IsolatedTasks = append(isolation.IsolatedTasks, timestamp)
			continue
		}
		if readable >= offset && (limit <= 0 || len(tasks) < limit) {
			tasks = append(tasks, task)
		}
		readable++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating task rows: %w", err)
	}
	if len(isolation.IsolatedTasks) > 0 {
		return tasks, isolation
	}
	return tasks, nil
}
