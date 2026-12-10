package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Shared query functions that work with both *sql.DB and *sql.Tx via the querier interface.

// listEpics returns epics matching the given filter.
func listEpics(ctx context.Context, q querier, filter storage.EpicFilter) ([]model.Epic, error) {
	var args []any
	var conditions []string

	appendProjectScope(&conditions, &args, "project_id", filter.ProjectIDs)

	if filter.ProjectID != "" {
		conditions = append(conditions, "project_id = ?")
		args = append(args, filter.ProjectID)
	}

	if filter.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, filter.Status)
	}

	return finishList(ctx, q, "SELECT id, project_id, name, description, status, priority, due_date, acceptance_criteria, created_at, updated_at FROM epics", conditions, args, filter.Limit, filter.Offset, "epic", scanEpic)
}

// getEpic retrieves a single epic by ID.
// Returns model.ErrNotFound if no epic exists with the given ID.
func getEpic(ctx context.Context, q querier, id string) (*model.Epic, error) {
	return getByID(ctx, q, "SELECT id, project_id, name, description, status, priority, due_date, acceptance_criteria, created_at, updated_at FROM epics WHERE id = ?", id, "epic", scanEpic)
}

// createEpic inserts a new epic and returns the created entity.
// Timestamps are generated in Go for consistency across storage backends.
// Returns model.ErrNotFound if the project_id references a non-existent project.
// Default priority is 5 if not specified (0).
func createEpic(ctx context.Context, q querier, p model.CreateEpic) (*model.Epic, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating epic: %w", err)
	}
	now := formatTime(time.Now())

	priority := p.Priority
	if priority == 0 {
		priority = 5
	}
	status := p.Status
	if status == "" {
		status = "planned"
	}

	var dueDateStr *string
	if p.DueDate != nil {
		s := formatTime(*p.DueDate)
		dueDateStr = &s
	}

	_, err = q.ExecContext(ctx,
		`INSERT INTO epics (id, project_id, name, description, status, priority, due_date, acceptance_criteria, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, p.ProjectID, p.Name, p.Description, status, priority, dueDateStr, p.AcceptanceCriteria, now, now,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("project %s: %w", p.ProjectID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating epic: %w", err)
	}

	return getEpic(ctx, q, id)
}

// updateEpic applies a partial update using optimistic concurrency control.
// Only non-nil fields in the UpdateEpic are changed. The update checks
// updated_at to detect concurrent modifications, returning model.ErrConflict
// if a race is detected.
func updateEpic(ctx context.Context, q querier, id string, p model.UpdateEpic) (*model.Epic, error) {
	// Read current state.
	current, err := getEpic(ctx, q, id)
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
	acceptanceCriteria := current.AcceptanceCriteria
	if p.AcceptanceCriteria != nil {
		acceptanceCriteria = *p.AcceptanceCriteria
	}
	priority := current.Priority
	if p.Priority != nil {
		priority = *p.Priority
	}

	// Handle double-pointer DueDate: nil = no change, non-nil = set or clear.
	dueDate := current.DueDate
	if p.DueDate != nil {
		dueDate = *p.DueDate
	}

	var dueDateStr *string
	if dueDate != nil {
		s := formatTime(*dueDate)
		dueDateStr = &s
	}

	newUpdatedAt := formatTime(time.Now())
	expectedTime := current.UpdatedAt
	if p.ExpectedUpdatedAt != nil {
		expectedTime = *p.ExpectedUpdatedAt
	}
	oldUpdatedAt := formatTime(expectedTime)

	result, err := q.ExecContext(ctx,
		`UPDATE epics SET name = ?, description = ?, status = ?, priority = ?, due_date = ?, acceptance_criteria = ?, updated_at = ?
		 WHERE id = ? AND updated_at = ?`,
		name, description, status, priority, dueDateStr, acceptanceCriteria, newUpdatedAt,
		id, oldUpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("updating epic %s: %w", id, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for epic %s", id),
		fmt.Errorf("epic %s: %w", id, model.ErrConflict),
	); err != nil {
		return nil, err
	}

	return getEpic(ctx, q, id)
}

// deleteEpic removes an epic by ID.
// Returns model.ErrNotFound if no epic exists with the given ID.
func deleteEpic(ctx context.Context, q querier, id string) error {
	return deleteByID(ctx, q, "epics", id, "epic")
}

// scanEpic scans an epic row from either *sql.Row or *sql.Rows.
func scanEpic(s scanner) (model.Epic, error) {
	var e model.Epic
	var createdAt, updatedAt string
	var dueDate sql.NullString

	err := s.Scan(&e.ID, &e.ProjectID, &e.Name, &e.Description, &e.Status, &e.Priority, &dueDate, &e.AcceptanceCriteria, &createdAt, &updatedAt)
	if err != nil {
		return model.Epic{}, err
	}

	e.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.Epic{}, fmt.Errorf("parsing created_at: %w", err)
	}
	e.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return model.Epic{}, fmt.Errorf("parsing updated_at: %w", err)
	}

	if dueDate.Valid {
		t, err := time.Parse(time.RFC3339Nano, dueDate.String)
		if err != nil {
			return model.Epic{}, fmt.Errorf("parsing due_date: %w", err)
		}
		e.DueDate = &t
	}

	return e, nil
}

func (s *SQLiteStore) ListEpics(ctx context.Context, filter storage.EpicFilter) ([]model.Epic, error) {
	return listEpics(ctx, s.db, filter)
}

func (s *SQLiteStore) GetEpic(ctx context.Context, id string) (*model.Epic, error) {
	return getEpic(ctx, s.db, id)
}

func (s *SQLiteStore) CreateEpic(ctx context.Context, p model.CreateEpic) (*model.Epic, error) {
	return createExported(s, "epics", func(v *model.Epic) string { return v.ID }, func() (*model.Epic, error) {
		return createEpic(ctx, s.db, p)
	})
}

func (s *SQLiteStore) UpdateEpic(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error) {
	return createExported(s, "epics", func(v *model.Epic) string { return v.ID }, func() (*model.Epic, error) {
		return updateEpic(ctx, s.db, id, p)
	})
}

func (s *SQLiteStore) DeleteEpic(ctx context.Context, id string) error {
	return deleteExported(s, "epics", id, func() error {
		return deleteEpic(ctx, s.db, id)
	})
}

func (t *txStore) ListEpics(ctx context.Context, filter storage.EpicFilter) ([]model.Epic, error) {
	return listEpics(ctx, t.tx, filter)
}

func (t *txStore) GetEpic(ctx context.Context, id string) (*model.Epic, error) {
	return getEpic(ctx, t.tx, id)
}

func (t *txStore) CreateEpic(ctx context.Context, p model.CreateEpic) (*model.Epic, error) {
	return createExported(t, "epics", func(v *model.Epic) string { return v.ID }, func() (*model.Epic, error) {
		return createEpic(ctx, t.tx, p)
	})
}

func (t *txStore) UpdateEpic(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error) {
	return createExported(t, "epics", func(v *model.Epic) string { return v.ID }, func() (*model.Epic, error) {
		return updateEpic(ctx, t.tx, id, p)
	})
}

func (t *txStore) DeleteEpic(ctx context.Context, id string) error {
	return deleteExported(t, "epics", id, func() error {
		return deleteEpic(ctx, t.tx, id)
	})
}
