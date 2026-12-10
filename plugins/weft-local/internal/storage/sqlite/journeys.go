package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Shared query functions that work with both *sql.DB and *sql.Tx via the querier interface.

// scanJourney scans a journey row from either *sql.Row or *sql.Rows.
func scanJourney(s scanner) (model.Journey, error) {
	var j model.Journey
	var epicID sql.NullString
	var dueDate sql.NullString
	var createdAt, updatedAt string

	err := s.Scan(&j.ID, &epicID, &j.Name, &j.Description, &j.Status, &j.Priority, &dueDate, &createdAt, &updatedAt)
	if err != nil {
		return model.Journey{}, err
	}

	if epicID.Valid {
		j.EpicID = epicID.String
	}

	if dueDate.Valid {
		t, err := time.Parse(time.RFC3339Nano, dueDate.String)
		if err != nil {
			return model.Journey{}, fmt.Errorf("parsing due_date: %w", err)
		}
		j.DueDate = &t
	}

	j.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.Journey{}, fmt.Errorf("parsing created_at: %w", err)
	}
	j.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return model.Journey{}, fmt.Errorf("parsing updated_at: %w", err)
	}

	return j, nil
}

func (s *SQLiteStore) ListJourneys(ctx context.Context, filter storage.JourneyFilter) ([]model.Journey, error) {
	return listJourneys(ctx, s.db, filter)
}

func (s *SQLiteStore) GetJourney(ctx context.Context, id string) (*model.Journey, error) {
	return getJourney(ctx, s.db, id)
}

func (s *SQLiteStore) CreateJourney(ctx context.Context, p model.CreateJourney) (*model.Journey, error) {
	return createExported(s, "journeys", func(v *model.Journey) string { return v.ID }, func() (*model.Journey, error) {
		return createJourney(ctx, s.db, p)
	})
}

func (s *SQLiteStore) UpdateJourney(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error) {
	return createExported(s, "journeys", func(v *model.Journey) string { return v.ID }, func() (*model.Journey, error) {
		return updateJourney(ctx, s.db, id, p)
	})
}

func (s *SQLiteStore) DeleteJourney(ctx context.Context, id string) error {
	return deleteExported(s, "journeys", id, func() error {
		return deleteJourney(ctx, s.db, id)
	})
}

func (t *txStore) ListJourneys(ctx context.Context, filter storage.JourneyFilter) ([]model.Journey, error) {
	return listJourneys(ctx, t.tx, filter)
}

func (t *txStore) GetJourney(ctx context.Context, id string) (*model.Journey, error) {
	return getJourney(ctx, t.tx, id)
}

func (t *txStore) CreateJourney(ctx context.Context, p model.CreateJourney) (*model.Journey, error) {
	return createExported(t, "journeys", func(v *model.Journey) string { return v.ID }, func() (*model.Journey, error) {
		return createJourney(ctx, t.tx, p)
	})
}

func (t *txStore) UpdateJourney(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error) {
	return createExported(t, "journeys", func(v *model.Journey) string { return v.ID }, func() (*model.Journey, error) {
		return updateJourney(ctx, t.tx, id, p)
	})
}

func (t *txStore) DeleteJourney(ctx context.Context, id string) error {
	return deleteExported(t, "journeys", id, func() error {
		return deleteJourney(ctx, t.tx, id)
	})
}

// listJourneys returns journeys matching the given filter.
func listJourneys(ctx context.Context, q querier, filter storage.JourneyFilter) ([]model.Journey, error) {
	var args []any
	var conditions []string
	appendProjectScope(&conditions, &args, "owner.project_id", filter.ProjectIDs)
	if filter.ProjectID != "" {
		conditions = append(conditions, "owner.project_id = ?")
		args = append(args, filter.ProjectID)
	}

	if filter.EpicID != "" {
		conditions = append(conditions, "user_journeys.epic_id = ?")
		args = append(args, filter.EpicID)
	}

	if filter.Status != "" {
		conditions = append(conditions, "user_journeys.status = ?")
		args = append(args, filter.Status)
	}

	return finishListOrdered(ctx, q, "SELECT user_journeys.id, user_journeys.epic_id, user_journeys.name, user_journeys.description, user_journeys.status, user_journeys.priority, user_journeys.due_date, user_journeys.created_at, user_journeys.updated_at FROM user_journeys LEFT JOIN epics AS owner ON owner.id = user_journeys.epic_id", conditions, args, " ORDER BY user_journeys.created_at DESC, user_journeys.id DESC", filter.Limit, filter.Offset, labels("journey"), scanJourney)
}

// getJourney retrieves a single journey by ID.
// Returns model.ErrNotFound if no journey exists with the given ID.
func getJourney(ctx context.Context, q querier, id string) (*model.Journey, error) {
	return getByID(ctx, q, "SELECT id, epic_id, name, description, status, priority, due_date, created_at, updated_at FROM user_journeys WHERE id = ?", id, "journey", scanJourney)
}

// createJourney inserts a new journey and returns the created entity.
// Timestamps are generated in Go for consistency across storage backends.
func createJourney(ctx context.Context, q querier, p model.CreateJourney) (*model.Journey, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating journey: %w", err)
	}
	now := formatTime(time.Now())

	priority := p.Priority
	if priority == 0 {
		priority = 5
	}
	status := p.Status
	if status == "" {
		status = "active"
	}

	// Handle nullable epic_id: empty or whitespace-only string means NULL.
	trimmedEpicID := strings.TrimSpace(p.EpicID)
	var epicID any
	if trimmedEpicID == "" {
		epicID = nil
	} else {
		epicID = trimmedEpicID
	}

	// Handle nullable due_date.
	var dueDate any
	if p.DueDate != nil {
		dueDate = formatTime(*p.DueDate)
	}

	_, err = q.ExecContext(ctx,
		`INSERT INTO user_journeys (id, epic_id, name, description, status, priority, due_date, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, epicID, p.Name, p.Description, status, priority, dueDate, now, now,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("epic %s: %w", p.EpicID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating journey: %w", err)
	}

	return getJourney(ctx, q, id)
}

// updateJourney applies a partial update using optimistic concurrency control.
// Only non-nil fields in the UpdateJourney are changed. The update checks
// updated_at to detect concurrent modifications, returning model.ErrConflict
// if a race is detected.
func updateJourney(ctx context.Context, q querier, id string, p model.UpdateJourney) (*model.Journey, error) {
	// Read current state.
	current, err := getJourney(ctx, q, id)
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

	// Handle nullable epic_id: nil means don't change, pointer-to-empty means set NULL, pointer-to-value means set value.
	epicID := current.EpicID
	if p.EpicID != nil {
		epicID = *p.EpicID
	}

	// Handle nullable due_date: nil means don't change, non-nil pointing to nil means clear, non-nil pointing to value means set.
	dueDate := current.DueDate
	if p.DueDate != nil {
		dueDate = *p.DueDate
	}

	// Convert epicID to database value (trim whitespace for robustness).
	trimmedEpicID := strings.TrimSpace(epicID)
	var dbEpicID any
	if trimmedEpicID == "" {
		dbEpicID = nil
	} else {
		dbEpicID = trimmedEpicID
	}

	// Convert dueDate to database value.
	var dbDueDate any
	if dueDate != nil {
		dbDueDate = formatTime(*dueDate)
	}

	newUpdatedAt := formatTime(time.Now())
	expectedTime := current.UpdatedAt
	if p.ExpectedUpdatedAt != nil {
		expectedTime = *p.ExpectedUpdatedAt
	}
	oldUpdatedAt := formatTime(expectedTime)

	result, err := q.ExecContext(ctx,
		`UPDATE user_journeys SET epic_id = ?, name = ?, description = ?, status = ?, priority = ?, due_date = ?, updated_at = ?
		 WHERE id = ? AND updated_at = ?`,
		dbEpicID, name, description, status, priority, dbDueDate, newUpdatedAt,
		id, oldUpdatedAt,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("epic %s: %w", epicID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("updating journey %s: %w", id, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for journey %s", id),
		fmt.Errorf("journey %s: %w", id, model.ErrConflict),
	); err != nil {
		return nil, err
	}

	return getJourney(ctx, q, id)
}

// deleteJourney removes a journey by ID.
// Returns model.ErrNotFound if no journey exists with the given ID.
func deleteJourney(ctx context.Context, q querier, id string) error {
	return deleteByID(ctx, q, "user_journeys", id, "journey")
}
