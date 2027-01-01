package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Shared query functions that work with both *sql.DB and *sql.Tx via the querier interface.

// scanDesign scans a design row from either *sql.Row or *sql.Rows.
func scanDesign(s scanner) (model.Design, error) {
	var d model.Design
	var createdAt, updatedAt string
	var reviewedAt sql.NullString

	err := s.Scan(&d.ID, &d.TaskID, &d.Content, &d.Author, &d.Status, &reviewedAt, &createdAt, &updatedAt)
	if err != nil {
		return model.Design{}, err
	}

	d.ReviewedAt, err = parseNullTime(reviewedAt, "reviewed_at")
	if err != nil {
		return model.Design{}, err
	}
	d.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.Design{}, fmt.Errorf("parsing created_at: %w", err)
	}
	d.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return model.Design{}, fmt.Errorf("parsing updated_at: %w", err)
	}

	return d, nil
}

func (s *SQLiteStore) ListDesigns(ctx context.Context, filter storage.DesignFilter) ([]model.Design, error) {
	return listDesigns(ctx, s.db, filter)
}

func (s *SQLiteStore) GetDesign(ctx context.Context, id string) (*model.Design, error) {
	return getDesign(ctx, s.db, id)
}

func (s *SQLiteStore) GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error) {
	return getDesignByTaskID(ctx, s.db, taskID)
}

func (s *SQLiteStore) CreateDesign(ctx context.Context, p model.CreateDesign) (*model.Design, error) {
	return createExported(s, "designs", func(v *model.Design) string { return v.ID }, func() (*model.Design, error) {
		return createDesign(ctx, s.db, p)
	})
}

func (s *SQLiteStore) UpdateDesign(ctx context.Context, id string, p model.UpdateDesign) (*model.Design, error) {
	if err := validateOrdinaryDesignUpdate(p); err != nil {
		return nil, err
	}
	return createExported(s, "designs", func(v *model.Design) string { return v.ID }, func() (*model.Design, error) {
		return updateDesign(ctx, s.db, id, p)
	})
}

func (s *SQLiteStore) DeleteDesign(ctx context.Context, id string) error {
	return deleteExported(s, "designs", id, func() error {
		return deleteDesign(ctx, s.db, id)
	})
}

func (t *txStore) ListDesigns(ctx context.Context, filter storage.DesignFilter) ([]model.Design, error) {
	return listDesigns(ctx, t.tx, filter)
}

func (t *txStore) GetDesign(ctx context.Context, id string) (*model.Design, error) {
	return getDesign(ctx, t.tx, id)
}

func (t *txStore) GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error) {
	return getDesignByTaskID(ctx, t.tx, taskID)
}

func (t *txStore) CreateDesign(ctx context.Context, p model.CreateDesign) (*model.Design, error) {
	return createExported(t, "designs", func(v *model.Design) string { return v.ID }, func() (*model.Design, error) {
		return createDesign(ctx, t.tx, p)
	})
}

func (t *txStore) UpdateDesign(ctx context.Context, id string, p model.UpdateDesign) (*model.Design, error) {
	if err := validateOrdinaryDesignUpdate(p); err != nil {
		return nil, err
	}
	return t.updateDesign(ctx, id, p)
}

func validateOrdinaryDesignUpdate(p model.UpdateDesign) error {
	if p.Status != nil && *p.Status == string(model.DesignStatusApproved) {
		if p.Content != nil {
			return fmt.Errorf("content replacement cannot approve a design: %w", model.ErrInvalid)
		}
		return fmt.Errorf("design approval requires an owned approval transaction: %w", model.ErrInvalid)
	}
	if p.Approver != nil {
		return fmt.Errorf("approver requires an owned approval transaction: %w", model.ErrInvalid)
	}
	return nil
}

func (t *txStore) updateDesign(ctx context.Context, id string, p model.UpdateDesign) (*model.Design, error) {
	return createExported(t, "designs", func(v *model.Design) string { return v.ID }, func() (*model.Design, error) {
		return updateDesign(ctx, t.tx, id, p)
	})
}

func (t *txStore) DeleteDesign(ctx context.Context, id string) error {
	return deleteExported(t, "designs", id, func() error {
		return deleteDesign(ctx, t.tx, id)
	})
}

// listDesigns returns designs matching the given filter.
func listDesigns(ctx context.Context, q querier, filter storage.DesignFilter) ([]model.Design, error) {
	var args []any
	conditions := []string{"designs.retired=0"}
	appendProjectScope(&conditions, &args, "owner.project_id", filter.ProjectIDs)
	if filter.ProjectID != "" {
		conditions = append(conditions, "owner.project_id = ?")
		args = append(args, filter.ProjectID)
	}

	if filter.TaskID != "" {
		conditions = append(conditions, "designs.task_id = ?")
		args = append(args, filter.TaskID)
	}

	if filter.Status != "" {
		conditions = append(conditions, "designs.status = ?")
		args = append(args, filter.Status)
	}

	return finishListOrdered(ctx, q, "SELECT designs.id, designs.task_id, designs.content, designs.author, designs.status, designs.reviewed_at, designs.created_at, designs.updated_at FROM designs LEFT JOIN tasks AS owner ON owner.id = designs.task_id", conditions, args, " ORDER BY designs.created_at DESC, designs.id DESC", filter.Limit, filter.Offset, labels("design"), scanDesign)
}

// getDesign retrieves a single design by ID.
// Returns model.ErrNotFound if no design exists with the given ID.
func getDesign(ctx context.Context, q querier, id string) (*model.Design, error) {
	return getByID(ctx, q, `SELECT id, task_id, content, author, status, reviewed_at, created_at, updated_at FROM designs WHERE id = ?`, id, "design", scanDesign)
}

// getDesignByTaskID retrieves a single design by task ID.
// Returns model.ErrNotFound if no design exists for the given task.
func getDesignByTaskID(ctx context.Context, q querier, taskID string) (*model.Design, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, task_id, content, author, status, reviewed_at, created_at, updated_at FROM designs WHERE retired=0 AND task_id = ?`,
		taskID,
	)

	d, err := scanDesign(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("design for task %s: %w", taskID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting design for task %s: %w", taskID, err)
	}

	return &d, nil
}

// createDesign inserts a new design and returns the created entity.
// Timestamps are generated in Go for consistency across storage backends.
// Returns model.ErrNotFound if task_id references a non-existent task.
// Returns model.ErrConflict if a design already exists for the given task.
func createDesign(ctx context.Context, q querier, p model.CreateDesign) (*model.Design, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating design: %w", err)
	}
	now := formatTime(time.Now())

	_, err = q.ExecContext(ctx,
		`INSERT INTO designs (id, task_id, content, author, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, p.TaskID, p.Content, p.Author, string(model.DesignStatusDraft), now, now,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("task %s: %w", p.TaskID, model.ErrNotFound)
		}
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("design for task %s: %w", p.TaskID, model.ErrConflict)
		}
		return nil, fmt.Errorf("creating design: %w", err)
	}

	return getDesign(ctx, q, id)
}

// updateDesign applies a partial update using optimistic concurrency control.
// Only non-nil fields in the UpdateDesign are changed. The update checks
// updated_at to detect concurrent modifications, returning model.ErrConflict
// if a race is detected.
func updateDesign(ctx context.Context, q querier, id string, p model.UpdateDesign) (*model.Design, error) {
	if p.Content != nil && p.Status != nil && *p.Status == string(model.DesignStatusApproved) {
		return nil, fmt.Errorf("content replacement cannot approve a design: %w", model.ErrInvalid)
	}
	// Read current state.
	current, err := getDesign(ctx, q, id)
	if err != nil {
		return nil, err // propagates ErrNotFound
	}

	// Overlay non-nil fields.
	content := current.Content
	if p.Content != nil {
		content = *p.Content
	}
	status := current.Status
	if p.Status != nil {
		status = *p.Status
	}
	reviewedAt := current.ReviewedAt
	if p.ReviewedAt != nil {
		reviewedAt = p.ReviewedAt
	}

	// Every content replacement establishes a new draft revision, including
	// identical bytes. Keep old approval evidence as immutable history.
	if p.Content != nil {
		status = string(model.DesignStatusDraft)
		reviewedAt = nil
	}
	newUpdatedAt := formatTime(time.Now())
	expectedTime := current.UpdatedAt
	if p.ExpectedUpdatedAt != nil {
		expectedTime = *p.ExpectedUpdatedAt
	}
	oldUpdatedAt := formatTime(expectedTime)

	// Author is deliberately omitted: creation-time authorship is immutable
	// through the ordinary update path.
	result, err := q.ExecContext(ctx,
		`UPDATE designs SET content = ?, status = ?, reviewed_at = ?, updated_at = ?
		 WHERE retired=0 AND id = ? AND updated_at = ?`,
		content, status, formatNullableTime(reviewedAt), newUpdatedAt,
		id, oldUpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("updating design %s: %w", id, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for design %s", id),
		fmt.Errorf("design %s: %w", id, model.ErrConflict),
	); err != nil {
		return nil, err
	}

	return getDesign(ctx, q, id)
}

// deleteDesign removes a design by ID, refusing while an active ad hoc
// acquisition still references its task or replacement binding.
// Returns model.ErrNotFound if no live design exists with the given ID.
func deleteDesign(ctx context.Context, q querier, id string) error {
	for attempt := 0; attempt < 2; attempt++ {
		result, err := q.ExecContext(ctx, `DELETE FROM designs WHERE id=? AND retired=0
 AND NOT EXISTS (
   SELECT 1 FROM adhoc_task_guards g
   WHERE g.task_id = designs.task_id
      OR (designs.replacement_binding IS NOT NULL AND g.binding_id = designs.replacement_binding)
 )`, id)
		if err != nil {
			return fmt.Errorf("deleting design %s: %w", id, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("checking rows affected for design %s: %w", id, err)
		}
		if affected == 1 {
			return nil
		}
		var taskID, replacement string
		err = q.QueryRowContext(ctx, `SELECT task_id, COALESCE(replacement_binding, '') FROM designs WHERE id=? AND retired=0`, id).Scan(&taskID, &replacement)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("design %s: %w", id, model.ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("inspecting design %s references: %w", id, err)
		}
		refusal := &storage.DesignDeleteRefusedError{DesignID: id, TaskID: taskID}
		if replacement != "" {
			var binding string
			err = q.QueryRowContext(ctx, `SELECT binding_id FROM adhoc_task_guards WHERE binding_id=?`, replacement).Scan(&binding)
			if err == nil {
				refusal.ReplacementBinding = binding
			} else if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("checking replacement binding for design %s: %w", id, err)
			}
		}
		var guard string
		err = q.QueryRowContext(ctx, `SELECT binding_id FROM adhoc_task_guards WHERE task_id=? ORDER BY binding_id LIMIT 1`, taskID).Scan(&guard)
		if err == nil {
			refusal.TaskGuardBinding = guard
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("checking task guard for design %s: %w", id, err)
		}
		if refusal.ReplacementBinding != "" || refusal.TaskGuardBinding != "" {
			return refusal
		}
	}
	return fmt.Errorf("design %s: %w", id, model.ErrConflict)
}
