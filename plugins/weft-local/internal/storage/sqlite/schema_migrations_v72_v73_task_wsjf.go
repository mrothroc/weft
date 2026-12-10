package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

const (
	taskWSJFUserValue       = "wsjf_user_value INTEGER CHECK(wsjf_user_value IS NULL OR (typeof(wsjf_user_value) = 'integer' AND wsjf_user_value BETWEEN 1 AND 10))"
	taskWSJFTimeCriticality = "wsjf_time_criticality INTEGER CHECK(wsjf_time_criticality IS NULL OR (typeof(wsjf_time_criticality) = 'integer' AND wsjf_time_criticality BETWEEN 1 AND 10))"
	taskWSJFRiskReduction   = "wsjf_risk_reduction INTEGER CHECK(wsjf_risk_reduction IS NULL OR (typeof(wsjf_risk_reduction) = 'integer' AND wsjf_risk_reduction BETWEEN 1 AND 10))"
	taskWSJFJobSize         = "wsjf_job_size INTEGER CHECK(wsjf_job_size IS NULL OR (typeof(wsjf_job_size) = 'integer' AND wsjf_job_size BETWEEN 1 AND 10))"
	taskWSJFScoredBy        = "wsjf_scored_by TEXT"
	taskWSJFScoredAt        = `wsjf_scored_at TEXT CHECK(
		(wsjf_user_value IS NULL AND wsjf_time_criticality IS NULL AND wsjf_risk_reduction IS NULL
			AND wsjf_job_size IS NULL AND wsjf_scored_by IS NULL AND wsjf_scored_at IS NULL)
		OR (wsjf_user_value IS NOT NULL AND wsjf_time_criticality IS NOT NULL AND wsjf_risk_reduction IS NOT NULL
			AND wsjf_job_size IS NOT NULL AND wsjf_scored_by IS NOT NULL AND trim(wsjf_scored_by) <> ''
			AND wsjf_scored_at IS NOT NULL AND trim(wsjf_scored_at) <> '')
	)`
	taskWSJFDefinitions = taskWSJFUserValue + ",\n" + taskWSJFTimeCriticality + ",\n" + taskWSJFRiskReduction +
		",\n" + taskWSJFJobSize + ",\n" + taskWSJFScoredBy + ",\n" + taskWSJFScoredAt
)

var taskWSJFColumnDefinitions = [...]string{
	taskWSJFUserValue, taskWSJFTimeCriticality, taskWSJFRiskReduction, taskWSJFJobSize, taskWSJFScoredBy, taskWSJFScoredAt,
}

func init() {
	migrationSteps = append(migrationSteps, declareMigration(72, 73, migrateTaskWSJF, preservesTables))
}

func migrateTaskWSJF(tx *sql.Tx) error {
	exists, err := hasTaskWSJFColumns(tx)
	if err != nil || exists {
		return err
	}
	for _, definition := range taskWSJFColumnDefinitions {
		if _, err := tx.Exec("ALTER TABLE tasks ADD COLUMN " + definition); err != nil {
			return fmt.Errorf("adding task scorecard column: %w", err)
		}
	}
	return nil
}

// hasTaskWSJFColumns accepts only the pre-score shape or the complete scorecard
// shape. A restamped store carrying only some of the columns needs repair.
func hasTaskWSJFColumns(q querier) (bool, error) {
	var ddl string
	if err := q.QueryRowContext(context.Background(), "SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'").Scan(&ddl); err != nil {
		return false, fmt.Errorf("reading task scorecard schema: %w", err)
	}
	normalized := normalizedDispatchDDL(ddl)
	present := 0
	for _, definition := range taskWSJFColumnDefinitions {
		name, _, _ := strings.Cut(definition, " ")
		if strings.Contains(normalized, name+" ") {
			if !strings.Contains(normalized, normalizedDispatchDDL(definition)) {
				return false, fmt.Errorf("incompatible task scorecard column: %s", name)
			}
			present++
		}
	}
	if present != 0 && present != len(taskWSJFColumnDefinitions) {
		return false, fmt.Errorf("incomplete task scorecard schema: %d columns", present)
	}
	return present != 0, nil
}
