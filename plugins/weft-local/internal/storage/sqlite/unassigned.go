package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"wefthq.dev/weft/core/sqlpaging"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// No lifecycle predicate: this inventory also exposes archived unassigned rows.
const unassignedRows = `WITH unassigned AS (
 SELECT 'releases' AS entity_type, id, 'missing_project_id' AS reason FROM releases WHERE project_id IS NULL OR project_id = ''
 UNION ALL SELECT 'tasks', id, 'missing_project_id' FROM tasks WHERE project_id IS NULL OR project_id = ''
 UNION ALL SELECT 'epics', id, 'missing_project_id' FROM epics WHERE project_id IS NULL OR project_id = ''
 UNION ALL SELECT 'decisions', id, 'missing_project_id' FROM decisions WHERE project_id IS NULL OR project_id = ''
 UNION ALL SELECT 'journeys', j.id, CASE WHEN e.id IS NULL THEN 'missing_epic' ELSE 'parent_missing_project_id' END
 FROM user_journeys j LEFT JOIN epics e ON e.id = j.epic_id WHERE e.project_id IS NULL OR e.project_id = ''
 UNION ALL SELECT 'designs', d.id, CASE WHEN t.id IS NULL THEN 'missing_task' ELSE 'parent_missing_project_id' END
 FROM designs d LEFT JOIN tasks t ON t.id = d.task_id WHERE t.project_id IS NULL OR t.project_id = ''
) `

// ReportUnassigned reads counts and a bounded page from one SQLite snapshot.
func (s *SQLiteStore) ReportUnassigned(ctx context.Context, limit, offset int) (*storage.UnassignedReport, error) {
	if limit < 1 || limit > 1000 || offset < 0 {
		return nil, fmt.Errorf("invalid report pagination: limit must be 1..1000; 'offset' must be nonnegative: %w", model.ErrInvalid)
	}
	tx, err := beginStoreTx(ctx, s.db, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // Cleanup after read-only commit or failure.
	report := storage.EmptyUnassignedReport(limit, offset)
	counts, err := tx.QueryContext(ctx, unassignedRows+"SELECT entity_type, COUNT(*) FROM unassigned GROUP BY entity_type")
	if err != nil {
		return nil, err
	}
	for counts.Next() {
		var entity string
		var count int
		if err := counts.Scan(&entity, &count); err != nil {
			_ = counts.Close()
			return nil, err
		}
		report.Counts[entity] = count
		report.Found += count
	}
	err = counts.Err()
	closeErr := counts.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	query, args := sqlpaging.Append(unassignedRows+"SELECT entity_type, id, reason FROM unassigned ORDER BY entity_type, id", nil, limit, offset)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var item storage.UnassignedItem
		if err := rows.Scan(&item.EntityType, &item.ID, &item.Reason); err != nil {
			_ = rows.Close()
			return nil, err
		}
		report.Items = append(report.Items, item)
	}
	err = rows.Err()
	closeErr = rows.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	report.Reported = len(report.Items)
	report.Pagination.Count = report.Reported
	report.Pagination.HasMore = offset < report.Found && report.Reported < report.Found-offset
	report.AppliedFilters.IncludeArchived = true
	return report, nil
}
