package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// CostExecutorSummary holds aggregated cost data for a single executor.
type CostExecutorSummary struct {
	ExecutorName  string
	InputTokens   int64
	OutputTokens  int64
	TotalAmount   float64
	SessionCount  int
	AverageAmount float64
}

// CostGroupSummary holds aggregated cost data for a plugin-owned group.
type CostGroupSummary struct {
	GroupKind     string
	GroupID       string
	GroupLabel    string
	InputTokens   int64
	OutputTokens  int64
	TotalAmount   float64
	SessionCount  int
	AverageAmount float64
}

// CostTotalSummary holds grand-total aggregated cost data.
type CostTotalSummary struct {
	InputTokens   int64
	OutputTokens  int64
	TotalAmount   float64
	SessionCount  int
	AverageAmount float64
}

// CostAggregator runs read-only cost aggregation queries over the plugin's
// SQLite schema. The SDLC joins stay plugin-owned; callers receive neutral
// summary rows.
type CostAggregator struct {
	db *sql.DB
}

// NewCostAggregator constructs a cost aggregator over an already-open DB.
func NewCostAggregator(db *sql.DB) *CostAggregator {
	return &CostAggregator{db: db}
}

// AggregateByExecutor returns cost summaries grouped by executor_name for
// records completed after since.
func (s *CostAggregator) AggregateByExecutor(ctx context.Context, since time.Time) ([]CostExecutorSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT executor_name,
		       SUM(input_tokens),
		       SUM(output_tokens),
		       SUM(cost_usd),
		       COUNT(*)
		FROM cost_records
		WHERE completed_at >= ?
		GROUP BY executor_name
		ORDER BY SUM(cost_usd) DESC`, formatTime(since))
	if err != nil {
		return nil, fmt.Errorf("aggregating by executor: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []CostExecutorSummary
	for rows.Next() {
		var summary CostExecutorSummary
		if err := rows.Scan(
			&summary.ExecutorName,
			&summary.InputTokens,
			&summary.OutputTokens,
			&summary.TotalAmount,
			&summary.SessionCount,
		); err != nil {
			return nil, fmt.Errorf("scanning executor summary: %w", err)
		}
		if summary.SessionCount > 0 {
			summary.AverageAmount = summary.TotalAmount / float64(summary.SessionCount)
		}
		results = append(results, summary)
	}
	return results, rows.Err()
}

// costGroupQuerySpec describes the SQL structure for a single grouping dimension.
type costGroupQuerySpec struct {
	selectPrefix  string
	fromJoin      string
	filterField   string
	groupByClause string
}

// costGroupQuerySpecs maps each supported group_kind to its SQL fragments.
var costGroupQuerySpecs = map[string]costGroupQuerySpec{
	"release": {
		selectPrefix:  "COALESCE(t.release_id, ''), COALESCE(r.name, '(no release)')",
		fromJoin:      "FROM cost_records c JOIN tasks t ON c.task_id = t.id LEFT JOIN releases r ON t.release_id = r.id",
		filterField:   "t.release_id",
		groupByClause: "COALESCE(t.release_id, '')",
	},
	"project": {
		selectPrefix:  "t.project_id, p.name",
		fromJoin:      "FROM cost_records c JOIN tasks t ON c.task_id = t.id JOIN projects p ON t.project_id = p.id",
		filterField:   "t.project_id",
		groupByClause: "t.project_id",
	},
}

// AggregateByGroup returns cost summaries grouped by a plugin-owned dimension
// for records completed after since. groupKind must be "release" or "project";
// groupID filters to one group when non-empty. The SQL JOINs resolve opaque IDs
// to labels through plugin tables.
func (s *CostAggregator) AggregateByGroup(ctx context.Context, groupKind string, groupID string, since time.Time) ([]CostGroupSummary, error) {
	spec, ok := costGroupQuerySpecs[groupKind]
	if !ok {
		return nil, fmt.Errorf("unknown group_kind %q (must be release or project)", groupKind)
	}

	query := fmt.Sprintf(`
		SELECT %s, SUM(c.input_tokens), SUM(c.output_tokens), SUM(c.cost_usd), COUNT(*)
		%s`, spec.selectPrefix, spec.fromJoin)

	args := []any{formatTime(since)}
	query += " WHERE c.completed_at >= ?"
	if groupID != "" {
		query += fmt.Sprintf(" AND %s = ?", spec.filterField)
		args = append(args, groupID)
	}
	query += fmt.Sprintf(" GROUP BY %s ORDER BY SUM(c.cost_usd) DESC", spec.groupByClause)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregating by %s: %w", groupKind, err)
	}
	defer func() { _ = rows.Close() }()

	var results []CostGroupSummary
	for rows.Next() {
		var summary CostGroupSummary
		summary.GroupKind = groupKind
		if err := rows.Scan(
			&summary.GroupID,
			&summary.GroupLabel,
			&summary.InputTokens,
			&summary.OutputTokens,
			&summary.TotalAmount,
			&summary.SessionCount,
		); err != nil {
			return nil, fmt.Errorf("scanning %s summary: %w", groupKind, err)
		}
		if summary.SessionCount > 0 {
			summary.AverageAmount = summary.TotalAmount / float64(summary.SessionCount)
		}
		results = append(results, summary)
	}
	return results, rows.Err()
}

// AggregateTotal returns a single grand-total cost summary for records
// completed after since.
func (s *CostAggregator) AggregateTotal(ctx context.Context, since time.Time) (*CostTotalSummary, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(input_tokens), 0),
		       COALESCE(SUM(output_tokens), 0),
		       COALESCE(SUM(cost_usd), 0),
		       COUNT(*)
		FROM cost_records
		WHERE completed_at >= ?`, formatTime(since))

	var summary CostTotalSummary
	if err := row.Scan(
		&summary.InputTokens,
		&summary.OutputTokens,
		&summary.TotalAmount,
		&summary.SessionCount,
	); err != nil {
		return nil, fmt.Errorf("aggregating total: %w", err)
	}
	if summary.SessionCount > 0 {
		summary.AverageAmount = summary.TotalAmount / float64(summary.SessionCount)
	}
	return &summary, nil
}
