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

// listReleases returns releases matching the given filter.
func listReleases(ctx context.Context, q querier, filter storage.ReleaseFilter) ([]model.Release, error) {
	var args []any
	var conditions []string

	appendProjectScope(&conditions, &args, "project_id", filter.ProjectIDs)

	if filter.ProjectID != "" {
		conditions = append(conditions, "project_id = ?")
		args = append(args, filter.ProjectID)
	}

	// Multi-status filter: when filter.Statuses is non-empty, emit
	// WHERE status IN (...) natively. This is the storage-side replacement
	// for an earlier adapter-side retrieval loop. When Statuses is set the
	// caller is being explicit about which statuses they want, so the
	// IncludeArchived default-exclude path is intentionally skipped —
	// if "archived" is in Statuses, archived rows are returned.
	// Precedence: Statuses wins over the single-value Status when both
	// are set (the multi-value filter is the explicit caller intent).
	if len(filter.Statuses) > 0 {
		placeholders := make([]string, len(filter.Statuses))
		for i, st := range filter.Statuses {
			placeholders[i] = "?"
			args = append(args, st)
		}
		conditions = append(conditions, "status IN ("+strings.Join(placeholders, ", ")+")")
	} else if filter.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, filter.Status)
	} else if !filter.IncludeArchived {
		conditions = append(conditions, "status != 'archived'")
	}

	if filter.Label != "" {
		// Match labels that contain the exact label value (comma-separated TEXT)
		conditions = append(conditions, "(labels = ? OR labels LIKE ? OR labels LIKE ? OR labels LIKE ?)")
		args = append(args, filter.Label, filter.Label+",%", "%,"+filter.Label, "%,"+filter.Label+",%")
	}

	return finishList(ctx, q, "SELECT id, project_id, name, description, status, reviewed_at, labels, source_sha, created_at, updated_at FROM releases", conditions, args, filter.Limit, filter.Offset, "release", scanRelease)
}

// getRelease retrieves a single release by ID.
// Returns model.ErrNotFound if no release exists with the given ID.
func getRelease(ctx context.Context, q querier, id string) (*model.Release, error) {
	return getByID(ctx, q, "SELECT id, project_id, name, description, status, reviewed_at, labels, source_sha, created_at, updated_at FROM releases WHERE id = ?", id, "release", scanRelease)
}

// createRelease inserts a new release and returns the created entity.
// Timestamps are generated in Go for consistency across storage backends.
// Returns model.ErrNotFound if the project_id references a non-existent project.
// Returns model.ErrConflict if a release with the same (project_id, name) already exists.
func createRelease(ctx context.Context, q querier, p model.CreateRelease) (*model.Release, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating release: %w", err)
	}
	now := formatTime(time.Now())

	status := p.Status
	if status == "" {
		status = string(model.ReleaseStatusPlanned)
	}
	labelsStr := strings.Join(p.Labels, ",")
	_, err = q.ExecContext(ctx,
		`INSERT INTO releases (id, project_id, name, description, status, reviewed_at, labels, source_sha, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, p.ProjectID, p.Name, p.Description, status, formatNullableTime(p.ReviewedAt), labelsStr, p.SourceSHA, now, now,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("release %q in project %s: %w", p.Name, p.ProjectID, model.ErrConflict)
		}
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("project %s: %w", p.ProjectID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating release: %w", err)
	}

	return getRelease(ctx, q, id)
}

// updateRelease applies a partial update using optimistic concurrency control.
// Only non-nil fields in the UpdateRelease are changed. The update checks
// updated_at to detect concurrent modifications, returning model.ErrConflict
// if a race is detected.
func updateRelease(ctx context.Context, q querier, id string, p model.UpdateRelease) (*model.Release, error) {
	// Read current state.
	current, err := getRelease(ctx, q, id)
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
	reviewedAt := formatNullableTime(current.ReviewedAt)
	if p.ReviewedAt != nil {
		reviewedAt = formatNullableTime(p.ReviewedAt)
	}
	labels := current.Labels
	if p.Labels != nil {
		labels = *p.Labels
	}
	labelsStr := strings.Join(labels, ",")
	sourceSHA := current.SourceSHA
	if p.SourceSHA != nil {
		sourceSHA = *p.SourceSHA
	}

	newUpdatedAt := formatTime(time.Now())
	expectedTime := current.UpdatedAt
	if p.ExpectedUpdatedAt != nil {
		expectedTime = *p.ExpectedUpdatedAt
	}
	oldUpdatedAt := formatTime(expectedTime)

	result, err := q.ExecContext(ctx,
		`UPDATE releases SET name = ?, description = ?, status = ?, reviewed_at = ?, labels = ?, source_sha = ?, updated_at = ?
		 WHERE id = ? AND updated_at = ?`,
		name, description, status, reviewedAt, labelsStr, sourceSHA, newUpdatedAt,
		id, oldUpdatedAt,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("release %q: %w", name, model.ErrConflict)
		}
		return nil, fmt.Errorf("updating release %s: %w", id, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for release %s", id),
		fmt.Errorf("release %s: %w", id, model.ErrConflict),
	); err != nil {
		return nil, err
	}

	return getRelease(ctx, q, id)
}

// deleteRelease removes a release by ID.
// Returns model.ErrNotFound if no release exists with the given ID.
func deleteRelease(ctx context.Context, q querier, id string) error {
	return deleteByID(ctx, q, "releases", id, "release")
}

// scanRelease scans a release row from either *sql.Row or *sql.Rows.
func scanRelease(s scanner) (model.Release, error) {
	var r model.Release
	var reviewedAt sql.NullString
	var labelsStr string
	var createdAt, updatedAt string

	err := s.Scan(&r.ID, &r.ProjectID, &r.Name, &r.Description, &r.Status, &reviewedAt, &labelsStr, &r.SourceSHA, &createdAt, &updatedAt)
	if err != nil {
		return model.Release{}, err
	}

	if labelsStr != "" {
		r.Labels = strings.Split(labelsStr, ",")
	}

	r.ReviewedAt, err = parseNullTime(reviewedAt, "reviewed_at")
	if err != nil {
		return model.Release{}, err
	}
	r.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.Release{}, fmt.Errorf("parsing created_at: %w", err)
	}
	r.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return model.Release{}, fmt.Errorf("parsing updated_at: %w", err)
	}

	return r, nil
}

func (s *SQLiteStore) ListReleases(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error) {
	return listReleases(ctx, s.db, filter)
}

func (s *SQLiteStore) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	return getRelease(ctx, s.db, id)
}

func (s *SQLiteStore) CreateRelease(ctx context.Context, p model.CreateRelease) (*model.Release, error) {
	return createExported(s, "releases", func(v *model.Release) string { return v.ID }, func() (*model.Release, error) {
		return createRelease(ctx, s.db, p)
	})
}

func (s *SQLiteStore) UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
	return createExported(s, "releases", func(v *model.Release) string { return v.ID }, func() (*model.Release, error) {
		return updateRelease(ctx, s.db, id, p)
	})
}

func (s *SQLiteStore) DeleteRelease(ctx context.Context, id string) error {
	return deleteExported(s, "releases", id, func() error {
		return deleteRelease(ctx, s.db, id)
	})
}

func (t *txStore) ListReleases(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error) {
	return listReleases(ctx, t.tx, filter)
}

func (t *txStore) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	return getRelease(ctx, t.tx, id)
}

func (t *txStore) CreateRelease(ctx context.Context, p model.CreateRelease) (*model.Release, error) {
	return createExported(t, "releases", func(v *model.Release) string { return v.ID }, func() (*model.Release, error) {
		return createRelease(ctx, t.tx, p)
	})
}

func (t *txStore) UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
	return createExported(t, "releases", func(v *model.Release) string { return v.ID }, func() (*model.Release, error) {
		return updateRelease(ctx, t.tx, id, p)
	})
}

func (t *txStore) DeleteRelease(ctx context.Context, id string) error {
	return deleteExported(t, "releases", id, func() error {
		return deleteRelease(ctx, t.tx, id)
	})
}
