package sqlite

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Shared query functions that work with both *sql.DB and *sql.Tx via the querier interface.

// listProjects returns projects matching the given filter.
func listProjects(ctx context.Context, q querier, filter storage.ProjectFilter) ([]model.Project, error) {
	var args []any
	var conditions []string

	if filter.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, filter.Status)
	}

	if len(filter.Statuses) > 0 {
		placeholders := make([]string, len(filter.Statuses))
		for i, s := range filter.Statuses {
			placeholders[i] = "?"
			args = append(args, s)
		}
		conditions = append(conditions, "status IN ("+strings.Join(placeholders, ", ")+")")
	}

	return finishList(ctx, q, "SELECT id, name, description, status, priority, process_name, created_at, updated_at FROM projects", conditions, args, filter.Limit, filter.Offset, "project", scanProject)
}

// getProject retrieves a single project by ID.
// Returns model.ErrNotFound if no project exists with the given ID.
func getProject(ctx context.Context, q querier, id string) (*model.Project, error) {
	return getByID(ctx, q, "SELECT id, name, description, status, priority, process_name, created_at, updated_at FROM projects WHERE id = ?", id, "project", scanProject)
}

// createProject inserts a new project and returns the created entity.
// Timestamps are generated in Go for consistency across storage backends.
//
// Status and priority fall back to the schema's defaults ('active' /
// 'medium') when the caller omits them. Invalid values surface as SQLite
// CHECK-constraint violations, which the service layer translates to
// model.ErrInvalid.
func createProject(ctx context.Context, q querier, p model.CreateProject) (*model.Project, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating project: %w", err)
	}
	now := formatTime(time.Now())

	status := p.Status
	if status == "" {
		status = "active"
	}
	priority := p.Priority
	if priority == "" {
		priority = "medium"
	}

	_, err = q.ExecContext(ctx,
		`INSERT INTO projects (id, name, description, status, priority, process_name, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, p.Name, p.Description, status, priority, p.ProcessName, now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("creating project: %w", err)
	}

	return getProject(ctx, q, id)
}

// updateProject applies a partial update using optimistic concurrency control.
// Only non-nil fields in the UpdateProject are changed. The update checks
// updated_at to detect concurrent modifications, returning model.ErrConflict
// if a race is detected.
func updateProject(ctx context.Context, q querier, id string, p model.UpdateProject) (*model.Project, error) {
	// Read current state.
	current, err := getProject(ctx, q, id)
	if err != nil {
		return nil, err // propagates ErrNotFound
	}

	// Overlay non-nil fields.
	name := current.Name
	if p.Name != nil {
		name = *p.Name
	}
	description := current.Description
	if p.Description != nil {
		description = *p.Description
	}
	status := current.Status
	if p.Status != nil {
		status = *p.Status
	}
	priority := current.Priority
	if p.Priority != nil {
		priority = *p.Priority
	}
	processName := current.ProcessName
	if p.ProcessName != nil {
		processName = *p.ProcessName
	}

	newUpdatedAt := formatTime(time.Now())
	expectedTime := current.UpdatedAt
	if p.ExpectedUpdatedAt != nil {
		expectedTime = *p.ExpectedUpdatedAt
	}
	oldUpdatedAt := formatTime(expectedTime)

	result, err := q.ExecContext(ctx,
		`UPDATE projects SET name = ?, description = ?, status = ?, priority = ?, process_name = ?, updated_at = ?
		 WHERE id = ? AND updated_at = ?`,
		name, description, status, priority, processName, newUpdatedAt,
		id, oldUpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("updating project %s: %w", id, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for project %s", id),
		fmt.Errorf("project %s: %w", id, model.ErrConflict),
	); err != nil {
		return nil, err
	}

	return getProject(ctx, q, id)
}

// deleteProject removes a project by ID.
// Returns model.ErrNotFound if no project exists with the given ID.
func deleteProject(ctx context.Context, q querier, id string) error {
	err := deleteByID(ctx, q, "projects", id, "project")
	if err != nil && strings.Contains(err.Error(), "dispatch_lifecycle_busy") {
		return reservationConflict("dispatch_lifecycle_busy")
	}
	return err
}

// scanProject scans a project row from either *sql.Row or *sql.Rows.
func scanProject(s scanner) (model.Project, error) {
	var p model.Project
	var createdAt, updatedAt string

	err := s.Scan(&p.ID, &p.Name, &p.Description, &p.Status, &p.Priority, &p.ProcessName, &createdAt, &updatedAt)
	if err != nil {
		return model.Project{}, err
	}

	p.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.Project{}, fmt.Errorf("parsing created_at: %w", err)
	}
	p.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return model.Project{}, fmt.Errorf("parsing updated_at: %w", err)
	}

	return p, nil
}

func (s *SQLiteStore) ListProjects(ctx context.Context, filter storage.ProjectFilter) ([]model.Project, error) {
	return listProjects(ctx, s.db, filter)
}

func (s *SQLiteStore) GetProject(ctx context.Context, id string) (*model.Project, error) {
	return getProject(ctx, s.db, id)
}

func (s *SQLiteStore) CreateProject(ctx context.Context, p model.CreateProject) (*model.Project, error) {
	return createExported(s, "projects", func(v *model.Project) string { return v.ID }, func() (*model.Project, error) {
		return createProject(ctx, s.db, p)
	})
}

func (s *SQLiteStore) UpdateProject(ctx context.Context, id string, p model.UpdateProject) (*model.Project, error) {
	return createExported(s, "projects", func(v *model.Project) string { return v.ID }, func() (*model.Project, error) {
		return updateProject(ctx, s.db, id, p)
	})
}

func (s *SQLiteStore) DeleteProject(ctx context.Context, id string) error {
	return deleteExported(s, "projects", id, func() error {
		return deleteProject(ctx, s.db, id)
	})
}

func (t *txStore) ListProjects(ctx context.Context, filter storage.ProjectFilter) ([]model.Project, error) {
	return listProjects(ctx, t.tx, filter)
}

func (t *txStore) GetProject(ctx context.Context, id string) (*model.Project, error) {
	return getProject(ctx, t.tx, id)
}

func (t *txStore) CreateProject(ctx context.Context, p model.CreateProject) (*model.Project, error) {
	return createExported(t, "projects", func(v *model.Project) string { return v.ID }, func() (*model.Project, error) {
		return createProject(ctx, t.tx, p)
	})
}

func (t *txStore) UpdateProject(ctx context.Context, id string, p model.UpdateProject) (*model.Project, error) {
	return createExported(t, "projects", func(v *model.Project) string { return v.ID }, func() (*model.Project, error) {
		return updateProject(ctx, t.tx, id, p)
	})
}

func (t *txStore) DeleteProject(ctx context.Context, id string) error {
	return deleteExported(t, "projects", id, func() error {
		return deleteProject(ctx, t.tx, id)
	})
}
