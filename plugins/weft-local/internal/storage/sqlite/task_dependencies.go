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

// scanTaskDependency scans a task dependency row from either *sql.Row or *sql.Rows.
func scanTaskDependency(s scanner) (model.TaskDependency, error) {
	var d model.TaskDependency
	var createdAt string

	err := s.Scan(&d.ID, &d.TaskID, &d.DependsOnTaskID, &createdAt)
	if err != nil {
		return model.TaskDependency{}, err
	}

	d.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.TaskDependency{}, fmt.Errorf("parsing created_at: %w", err)
	}

	return d, nil
}

// createTaskDependency inserts a new task dependency edge.
// Returns model.ErrNotFound if task_id or depends_on_task_id references a non-existent task.
// Returns model.ErrConflict if the dependency already exists.
// Returns model.ErrInvalid if the dependency would create a cycle.
func createTaskDependency(ctx context.Context, q querier, p model.CreateTaskDependency) (*model.TaskDependency, error) {
	if p.TaskID == "" || p.DependsOnTaskID == "" {
		return nil, fmt.Errorf("task_id and depends_on_task_id are required: %w", model.ErrInvalid)
	}
	if p.TaskID == p.DependsOnTaskID {
		return nil, fmt.Errorf("a task cannot depend on itself: %w", model.ErrInvalid)
	}

	// Check for cycles before inserting.
	hasCycle, err := hasTaskDependencyCycle(ctx, q, p.TaskID, p.DependsOnTaskID)
	if err != nil {
		return nil, fmt.Errorf("checking for cycles: %w", err)
	}
	if hasCycle {
		return nil, fmt.Errorf("dependency %s -> %s would create a cycle: %w", p.TaskID, p.DependsOnTaskID, model.ErrInvalid)
	}

	id, idErr := model.GenerateID()
	if idErr != nil {
		return nil, fmt.Errorf("creating task dependency: %w", idErr)
	}
	now := formatTime(time.Now())

	_, err = q.ExecContext(ctx,
		`INSERT INTO task_dependencies (id, task_id, depends_on_task_id, created_at)
		 VALUES (?, ?, ?, ?)`,
		id, p.TaskID, p.DependsOnTaskID, now,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("task %s or %s: %w", p.TaskID, p.DependsOnTaskID, model.ErrNotFound)
		}
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("dependency %s -> %s already exists: %w", p.TaskID, p.DependsOnTaskID, model.ErrConflict)
		}
		return nil, fmt.Errorf("creating task dependency: %w", err)
	}

	return getTaskDependency(ctx, q, id)
}

// getTaskDependency retrieves a single task dependency by ID.
func getTaskDependency(ctx context.Context, q querier, id string) (*model.TaskDependency, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, task_id, depends_on_task_id, created_at FROM task_dependencies WHERE id = ?`,
		id,
	)

	d, err := scanTaskDependency(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("task dependency %s: %w", id, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting task dependency %s: %w", id, err)
	}

	return &d, nil
}

// deleteTaskDependency removes a task dependency by ID.
// Returns model.ErrNotFound if no dependency exists with the given ID.
func deleteTaskDependency(ctx context.Context, q querier, id string) error {
	result, err := q.ExecContext(ctx, "DELETE FROM task_dependencies WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("deleting task dependency %s: %w", id, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for task dependency %s", id),
		fmt.Errorf("task dependency %s: %w", id, model.ErrNotFound),
	); err != nil {
		return err
	}

	return nil
}

// listTaskDependencies returns task dependencies matching the given filter.
func listTaskDependencies(ctx context.Context, q querier, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	query := `SELECT id, task_id, depends_on_task_id, created_at FROM task_dependencies`
	var args []any
	var conditions []string

	if filter.TaskID != "" {
		conditions = append(conditions, "task_id = ?")
		args = append(args, filter.TaskID)
	}

	if filter.TaskIDs != nil {
		if len(filter.TaskIDs) == 0 {
			return []model.TaskDependency{}, nil
		}
		placeholders := make([]string, len(filter.TaskIDs))
		for i, taskID := range filter.TaskIDs {
			placeholders[i] = "?"
			args = append(args, taskID)
		}
		conditions = append(conditions, "task_id IN ("+strings.Join(placeholders, ", ")+")")
	}

	if filter.DependsOnTaskID != "" {
		conditions = append(conditions, "depends_on_task_id = ?")
		args = append(args, filter.DependsOnTaskID)
	}

	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}

	// This whole-result read needs a stable total order, not chronological tie
	// ordering: no caller performs latest-wins selection, and id matches the
	// package convention.
	query += " ORDER BY created_at DESC, id DESC"

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing task dependencies: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var deps []model.TaskDependency
	for rows.Next() {
		d, err := scanTaskDependency(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning task dependency: %w", err)
		}
		deps = append(deps, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating task dependency rows: %w", err)
	}

	// Return empty slice instead of nil for consistent JSON serialization.
	if deps == nil {
		deps = []model.TaskDependency{}
	}

	return deps, nil
}

// hasTaskDependencyCycle checks whether adding an edge from taskID -> dependsOnTaskID
// would create a cycle. It does a BFS from dependsOnTaskID through existing edges
// to see if it can reach taskID.
func hasTaskDependencyCycle(ctx context.Context, q querier, taskID, dependsOnTaskID string) (bool, error) {
	return hasCycle(ctx, q, taskID, dependsOnTaskID, func(ctx context.Context, q querier, nodeID string) ([]string, error) {
		rows, err := q.QueryContext(ctx,
			`SELECT depends_on_task_id FROM task_dependencies WHERE task_id = ?`,
			nodeID,
		)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()

		var neighbors []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			neighbors = append(neighbors, id)
		}
		return neighbors, rows.Err()
	})
}

func (s *SQLiteStore) CreateTaskDependency(ctx context.Context, p model.CreateTaskDependency) (*model.TaskDependency, error) {
	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		return nil, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	dep, err := createTaskDependency(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing transaction: %w", err)
	}
	s.maybeExport("task_dependencies", dep.ID, dep)
	return dep, nil
}

func (s *SQLiteStore) DeleteTaskDependency(ctx context.Context, id string) error {
	if err := deleteTaskDependency(ctx, s.db, id); err != nil {
		return err
	}
	s.maybeRemoveExport("task_dependencies", id)
	return nil
}

func (s *SQLiteStore) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	return listTaskDependencies(ctx, s.db, filter)
}

func (s *SQLiteStore) HasTaskDependencyCycle(ctx context.Context, taskID, dependsOnTaskID string) (bool, error) {
	return hasTaskDependencyCycle(ctx, s.db, taskID, dependsOnTaskID)
}

func (t *txStore) CreateTaskDependency(ctx context.Context, p model.CreateTaskDependency) (*model.TaskDependency, error) {
	dep, err := createTaskDependency(ctx, t.tx, p)
	if err != nil {
		return nil, err
	}
	t.maybeExport("task_dependencies", dep.ID, dep)
	return dep, nil
}

func (t *txStore) DeleteTaskDependency(ctx context.Context, id string) error {
	if err := deleteTaskDependency(ctx, t.tx, id); err != nil {
		return err
	}
	t.maybeRemoveExport("task_dependencies", id)
	return nil
}

func (t *txStore) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	return listTaskDependencies(ctx, t.tx, filter)
}

func (t *txStore) HasTaskDependencyCycle(ctx context.Context, taskID, dependsOnTaskID string) (bool, error) {
	return hasTaskDependencyCycle(ctx, t.tx, taskID, dependsOnTaskID)
}
