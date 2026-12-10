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

// scanReleaseDependency scans a release dependency row from either *sql.Row or *sql.Rows.
func scanReleaseDependency(s scanner) (model.ReleaseDependency, error) {
	var d model.ReleaseDependency
	var createdAt string

	err := s.Scan(&d.ID, &d.ReleaseID, &d.DependsOnReleaseID, &createdAt)
	if err != nil {
		return model.ReleaseDependency{}, err
	}

	d.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.ReleaseDependency{}, fmt.Errorf("parsing created_at: %w", err)
	}

	return d, nil
}

// createReleaseDependency inserts a new release dependency edge.
// Returns model.ErrNotFound if release_id or depends_on_release_id references a non-existent release.
// Returns model.ErrConflict if the dependency already exists.
// Returns model.ErrInvalid if the dependency would create a cycle.
func createReleaseDependency(ctx context.Context, q querier, p model.CreateReleaseDependency) (*model.ReleaseDependency, error) {
	if p.ReleaseID == "" || p.DependsOnReleaseID == "" {
		return nil, fmt.Errorf("release_id and depends_on_release_id are required: %w", model.ErrInvalid)
	}
	if p.ReleaseID == p.DependsOnReleaseID {
		return nil, fmt.Errorf("a release cannot depend on itself: %w", model.ErrInvalid)
	}

	// Check for cycles before inserting.
	hasCycle, err := hasReleaseDependencyCycle(ctx, q, p.ReleaseID, p.DependsOnReleaseID)
	if err != nil {
		return nil, fmt.Errorf("checking for cycles: %w", err)
	}
	if hasCycle {
		return nil, fmt.Errorf("dependency %s -> %s would create a cycle: %w", p.ReleaseID, p.DependsOnReleaseID, model.ErrInvalid)
	}

	id, idErr := model.GenerateID()
	if idErr != nil {
		return nil, fmt.Errorf("creating release dependency: %w", idErr)
	}
	now := formatTime(time.Now())

	_, err = q.ExecContext(ctx,
		`INSERT INTO release_dependencies (id, release_id, depends_on_release_id, created_at)
		 VALUES (?, ?, ?, ?)`,
		id, p.ReleaseID, p.DependsOnReleaseID, now,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("release %s or %s: %w", p.ReleaseID, p.DependsOnReleaseID, model.ErrNotFound)
		}
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("dependency %s -> %s already exists: %w", p.ReleaseID, p.DependsOnReleaseID, model.ErrConflict)
		}
		return nil, fmt.Errorf("creating release dependency: %w", err)
	}

	return getReleaseDependency(ctx, q, id)
}

// getReleaseDependency retrieves a single release dependency by ID.
func getReleaseDependency(ctx context.Context, q querier, id string) (*model.ReleaseDependency, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, release_id, depends_on_release_id, created_at FROM release_dependencies WHERE id = ?`,
		id,
	)

	d, err := scanReleaseDependency(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("release dependency %s: %w", id, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting release dependency %s: %w", id, err)
	}

	return &d, nil
}

// deleteReleaseDependency removes a release dependency by ID.
// Returns model.ErrNotFound if no dependency exists with the given ID.
func deleteReleaseDependency(ctx context.Context, q querier, id string) error {
	result, err := q.ExecContext(ctx, "DELETE FROM release_dependencies WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("deleting release dependency %s: %w", id, err)
	}

	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for release dependency %s", id),
		fmt.Errorf("release dependency %s: %w", id, model.ErrNotFound),
	); err != nil {
		return err
	}

	return nil
}

// listReleaseDependencies returns release dependencies matching the given filter.
func listReleaseDependencies(ctx context.Context, q querier, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	query := `SELECT id, release_id, depends_on_release_id, created_at FROM release_dependencies`
	var args []any
	var conditions []string

	if filter.ReleaseID != "" {
		conditions = append(conditions, "release_id = ?")
		args = append(args, filter.ReleaseID)
	}

	if filter.DependsOnReleaseID != "" {
		conditions = append(conditions, "depends_on_release_id = ?")
		args = append(args, filter.DependsOnReleaseID)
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
		return nil, fmt.Errorf("listing release dependencies: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var deps []model.ReleaseDependency
	for rows.Next() {
		d, err := scanReleaseDependency(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning release dependency: %w", err)
		}
		deps = append(deps, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating release dependency rows: %w", err)
	}

	// Return empty slice instead of nil for consistent JSON serialization.
	if deps == nil {
		deps = []model.ReleaseDependency{}
	}

	return deps, nil
}

// hasReleaseDependencyCycle checks whether adding an edge from releaseID -> dependsOnReleaseID
// would create a cycle. It does a BFS from dependsOnReleaseID through existing edges
// to see if it can reach releaseID.
func hasReleaseDependencyCycle(ctx context.Context, q querier, releaseID, dependsOnReleaseID string) (bool, error) {
	return hasCycle(ctx, q, releaseID, dependsOnReleaseID, func(ctx context.Context, q querier, nodeID string) ([]string, error) {
		rows, err := q.QueryContext(ctx,
			`SELECT depends_on_release_id FROM release_dependencies WHERE release_id = ?`,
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

func (s *SQLiteStore) CreateReleaseDependency(ctx context.Context, p model.CreateReleaseDependency) (*model.ReleaseDependency, error) {
	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		return nil, fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	dep, err := createReleaseDependency(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing transaction: %w", err)
	}
	s.maybeExport("release_dependencies", dep.ID, dep)
	return dep, nil
}

func (s *SQLiteStore) DeleteReleaseDependency(ctx context.Context, id string) error {
	if err := deleteReleaseDependency(ctx, s.db, id); err != nil {
		return err
	}
	s.maybeRemoveExport("release_dependencies", id)
	return nil
}

func (s *SQLiteStore) ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	return listReleaseDependencies(ctx, s.db, filter)
}

func (s *SQLiteStore) HasReleaseDependencyCycle(ctx context.Context, releaseID, dependsOnReleaseID string) (bool, error) {
	return hasReleaseDependencyCycle(ctx, s.db, releaseID, dependsOnReleaseID)
}

func (t *txStore) CreateReleaseDependency(ctx context.Context, p model.CreateReleaseDependency) (*model.ReleaseDependency, error) {
	dep, err := createReleaseDependency(ctx, t.tx, p)
	if err != nil {
		return nil, err
	}
	t.maybeExport("release_dependencies", dep.ID, dep)
	return dep, nil
}

func (t *txStore) DeleteReleaseDependency(ctx context.Context, id string) error {
	if err := deleteReleaseDependency(ctx, t.tx, id); err != nil {
		return err
	}
	t.maybeRemoveExport("release_dependencies", id)
	return nil
}

func (t *txStore) ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	return listReleaseDependencies(ctx, t.tx, filter)
}

func (t *txStore) HasReleaseDependencyCycle(ctx context.Context, releaseID, dependsOnReleaseID string) (bool, error) {
	return hasReleaseDependencyCycle(ctx, t.tx, releaseID, dependsOnReleaseID)
}
