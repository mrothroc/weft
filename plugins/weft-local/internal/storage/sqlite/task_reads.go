package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

const taskReadColumns = `id, project_id, epic_id, journey_id, release_id, title, description,
	acceptance_criteria, status, priority, assigned_to, claimed_by, claimed_at,
	locked_by, estimated_hours, created_at, updated_at, completed_at, ` + taskWSJFColumns

const taskWSJFColumns = "wsjf_user_value, wsjf_time_criticality, wsjf_risk_reduction, wsjf_job_size, wsjf_scored_by, wsjf_scored_at"

// Shared query functions that work with both *sql.DB and *sql.Tx via the querier interface.

// scanTask enforces canonical timestamps for list isolation and lexical ordering.
func scanTask(s scanner) (model.Task, error) {
	return scanTaskWithTimestampPolicy(s, true)
}

// scanTaskTolerant preserves non-list reads of every RFC3339Nano-parseable value.
// It returns parsed instants without rewriting stored timestamp spellings.
func scanTaskTolerant(s scanner) (model.Task, error) {
	return scanTaskWithTimestampPolicy(s, false)
}

func scanTaskWithTimestampPolicy(s scanner, requireCanonical bool) (model.Task, error) {
	var t model.Task
	var epicID, journeyID, releaseID sql.NullString
	var completedAt sql.NullString
	var claimedAt sql.NullString
	var createdAt, updatedAt string
	var userValue, timeCriticality, riskReduction, jobSize sql.NullInt64
	var scoredBy, scoredAt sql.NullString

	err := s.Scan(&t.ID, &t.ProjectID, &epicID, &journeyID, &releaseID, &t.Title, &t.Description,
		&t.AcceptanceCriteria, &t.Status, &t.Priority, &t.AssignedTo, &t.ClaimedBy, &claimedAt,
		&t.LockedBy, &t.EstimatedHours, &createdAt, &updatedAt, &completedAt,
		&userValue, &timeCriticality, &riskReduction, &jobSize, &scoredBy, &scoredAt)
	if err != nil {
		return model.Task{}, err
	}

	if epicID.Valid {
		t.EpicID = epicID.String
	}
	if journeyID.Valid {
		t.JourneyID = journeyID.String
	}
	if releaseID.Valid {
		t.ReleaseID = releaseID.String
	}

	if claimedAt.Valid {
		ca, err := parseTaskTimestamp(t.ID, "claimed_at", claimedAt.String, requireCanonical)
		if err != nil {
			return model.Task{}, err
		}
		t.ClaimedAt = &ca
	}

	if completedAt.Valid {
		ct, err := parseTaskTimestamp(t.ID, "completed_at", completedAt.String, requireCanonical)
		if err != nil {
			return model.Task{}, err
		}
		t.CompletedAt = &ct
	}

	t.CreatedAt, err = parseTaskTimestamp(t.ID, "created_at", createdAt, requireCanonical)
	if err != nil {
		return model.Task{}, err
	}
	t.UpdatedAt, err = parseTaskTimestamp(t.ID, "updated_at", updatedAt, requireCanonical)
	if err != nil {
		return model.Task{}, err
	}

	if scoredAt.Valid {
		at, err := parseTaskTimestamp(t.ID, "wsjf_scored_at", scoredAt.String, requireCanonical)
		if err != nil {
			return model.Task{}, err
		}
		t.TaskWSJF = &model.TaskWSJF{
			WSJFFactors: model.WSJFFactors{
				UserValue: int(userValue.Int64), TimeCriticality: int(timeCriticality.Int64),
				RiskReduction: int(riskReduction.Int64), JobSize: int(jobSize.Int64),
			},
			ScoredBy: scoredBy.String,
			ScoredAt: at,
		}
		t.WSJF = model.FormatWSJF(t.TaskWSJF)
	}
	return t, nil
}

// taskWSJFOrder derives integer hundredths from nullable factors. Every scored
// row has all four factors and a positive size, so only unscored rows yield NULL.
const taskWSJFOrder = `((200 * (wsjf_user_value + wsjf_time_criticality + wsjf_risk_reduction) + wsjf_job_size) / (2 * wsjf_job_size))`

// listTasks returns tasks matching the given filter.
func listTasks(ctx context.Context, q querier, filter storage.TaskFilter) ([]model.Task, error) {
	query := `SELECT ` + taskReadColumns + ` FROM tasks`
	var args []any
	var conditions []string

	appendProjectScope(&conditions, &args, "project_id", filter.ProjectIDs)

	if filter.ProjectID != "" {
		conditions = append(conditions, "project_id = ?")
		args = append(args, filter.ProjectID)
	}

	if filter.EpicID != "" {
		conditions = append(conditions, "epic_id = ?")
		args = append(args, filter.EpicID)
	}

	if filter.JourneyID != "" {
		conditions = append(conditions, "journey_id = ?")
		args = append(args, filter.JourneyID)
	}

	if filter.ReleaseID != "" {
		conditions = append(conditions, "release_id = ?")
		args = append(args, filter.ReleaseID)
	}

	if filter.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, filter.Status)
	}

	if filter.Priority != "" {
		conditions = append(conditions, "priority = ?")
		args = append(args, filter.Priority)
	}

	if filter.AssignedTo != "" {
		conditions = append(conditions, "assigned_to = ?")
		args = append(args, filter.AssignedTo)
	}

	if filter.ClaimedBefore != nil {
		conditions = append(conditions, "(claimed_at IS NULL OR claimed_at < ?)")
		args = append(args, formatTime(*filter.ClaimedBefore))
	}

	// created_at can tie to the fixed-precision second/sub-second boundary for
	// rows written in the same instant; id is the immutable primary key, so it
	// supplies a deterministic secondary sort that keeps paginated pages
	// stable. Direction matches the created_at DESC primary key.
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	if filter.OrderBy == storage.TaskOrderWSJF {
		query += " ORDER BY " + taskWSJFOrder + " DESC, id ASC"
	} else {
		query += " ORDER BY created_at DESC, id DESC"
	}
	return scanTaskList(ctx, q, query, args, filter.Limit, filter.Offset)
}

func countReleaseTasksByStatus(ctx context.Context, q querier, releaseID string) (map[model.TaskStatus]int, error) {
	rows, err := q.QueryContext(ctx, `SELECT status, COUNT(*) FROM tasks WHERE release_id = ? GROUP BY status`, releaseID)
	if err != nil {
		return nil, fmt.Errorf("counting release tasks by status: %w", err)
	}
	defer func() { _ = rows.Close() }()
	counts := make(map[model.TaskStatus]int)
	for rows.Next() {
		var status model.TaskStatus
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, fmt.Errorf("scanning release task status count: %w", err)
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading release task status counts: %w", err)
	}
	return counts, nil
}

// taskReleaseChunk caps the number of release IDs bound into a single
// `WHERE release_id IN (...)` query. SQLite's default
// SQLITE_LIMIT_VARIABLE_NUMBER (SQLITE_MAX_VARIABLE_NUMBER) is 999, and each
// release ID contributes one bound placeholder, so a batch larger than 999 IDs
// would fail the statement with "too many SQL variables". 500 stays well under
// that ceiling and matches the chunk size used by the work-session hydration
// path (see work_sessions.go workSessionHydrateChunk).
const taskReleaseChunk = 500

// listTasksForReleases returns every task whose release_id is in the given set,
// using one chunked `WHERE release_id IN (...)` query per chunk of at most
// taskReleaseChunk IDs. This collapses the SDLC queue frontier's former O(N)
// per-release ListTasks fan-out into O(ceil(N/500)) round-trips. Duplicate IDs
// are de-duplicated before querying. Ordering is not guaranteed across releases.
func listTasksForReleases(ctx context.Context, q querier, releaseIDs []string) ([]model.Task, error) {
	if len(releaseIDs) == 0 {
		return []model.Task{}, nil
	}

	// De-duplicate while preserving first-seen order so the placeholder count
	// matches the bound-arg count and we never bind the same ID twice.
	seen := make(map[string]struct{}, len(releaseIDs))
	uniqueIDs := make([]string, 0, len(releaseIDs))
	for _, id := range releaseIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}

	const selectCols = `SELECT ` + taskReadColumns + ` FROM tasks`

	tasks := make([]model.Task, 0, len(uniqueIDs))
	for start := 0; start < len(uniqueIDs); start += taskReleaseChunk {
		end := start + taskReleaseChunk
		if end > len(uniqueIDs) {
			end = len(uniqueIDs)
		}
		chunk := uniqueIDs[start:end]

		placeholders := strings.TrimRight(strings.Repeat("?,", len(chunk)), ",")
		query := selectCols + " WHERE release_id IN (" + placeholders + ") ORDER BY created_at DESC, id DESC"

		args := make([]any, 0, len(chunk))
		for _, id := range chunk {
			args = append(args, id)
		}

		if err := func() error {
			rows, err := q.QueryContext(ctx, query, args...)
			if err != nil {
				return fmt.Errorf("listing tasks for releases: %w", err)
			}
			defer func() { _ = rows.Close() }()

			for rows.Next() {
				t, err := scanTaskTolerant(rows)
				if err != nil {
					return fmt.Errorf("scanning task: %w", err)
				}
				tasks = append(tasks, t)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterating task rows: %w", err)
			}
			return nil
		}(); err != nil {
			return nil, err
		}
	}

	return tasks, nil
}

// listReclaimableClaimedTasks returns owned-status tasks whose claim timestamp
// is at or before cutoff and which have no progress logged after cutoff.
func listReclaimableClaimedTasks(ctx context.Context, q querier, cutoff time.Time) ([]model.Task, error) {
	query := `SELECT ` + taskReadColumns + ` FROM tasks
		WHERE status IN (?, ?)
		  AND (claimed_at IS NULL OR claimed_at <= ?)
		  AND NOT EXISTS (
			SELECT 1
			FROM task_progress
			WHERE task_progress.task_id = tasks.id
			  AND task_progress.logged_at > ?
		  )
		ORDER BY created_at DESC, id DESC`
	cutoffText := formatTime(cutoff)

	rows, err := q.QueryContext(ctx, query, model.TaskStatusClaimed, model.TaskStatusInProgress, cutoffText, cutoffText)
	if err != nil {
		return nil, fmt.Errorf("listing reclaimable claimed tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	tasks := make([]model.Task, 0, 32)
	for rows.Next() {
		task, err := scanTaskTolerant(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning reclaimable task: %w", err)
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating reclaimable task rows: %w", err)
	}
	return tasks, nil
}

func countMalformedTaskLifecycleRows(ctx context.Context, q querier) (int, error) {
	var count int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks
		WHERE (status = 'claimed' AND (trim(claimed_by) = '' OR claimed_at IS NULL))
		   OR (status = 'in_progress' AND trim(claimed_by) = '')
		   OR (status = 'completed' AND (completed_at IS NULL OR trim(claimed_by) != '' OR claimed_at IS NOT NULL))`).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("counting malformed task lifecycle rows: %w", err)
	}
	return count, nil
}

// getTask retrieves a single task by ID.
// Returns model.ErrNotFound if no task exists with the given ID.
func getTask(ctx context.Context, q querier, id string) (*model.Task, error) {
	row := q.QueryRowContext(ctx,
		`SELECT `+taskReadColumns+` FROM tasks WHERE id = ?`,
		id,
	)

	t, err := scanTaskTolerant(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("task %s: %w", id, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting task %s: %w", id, err)
	}

	return &t, nil
}
