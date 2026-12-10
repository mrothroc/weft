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

// scanReviewResult scans a review_result row from either *sql.Row or
// *sql.Rows. Scans release_id + source_sha alongside the legacy columns,
// mirroring the host's internal/storage/sqlite/review_results.go scan
// shape. Title/Content/Score/AgentName are populated by the service layer
// only; the local SQLite store does not persist them (matches host
// local-mode behavior).
func scanReviewResult(s scanner) (model.ReviewResult, error) {
	var r model.ReviewResult
	var releaseID, taskID sql.NullString
	var sourceSHA string
	var reviewedAt, createdAt string

	err := s.Scan(&r.ID, &taskID, &releaseID, &r.ReviewType, &r.Verdict, &r.FindingsJSON, &sourceSHA, &reviewedAt, &createdAt, &r.EvidenceJSON)
	if err != nil {
		return model.ReviewResult{}, err
	}
	r.TaskID = taskID.String
	if releaseID.Valid {
		r.ReleaseID = releaseID.String
	}
	r.SourceSHA = sourceSHA

	r.ReviewedAt, err = time.Parse(time.RFC3339Nano, reviewedAt)
	if err != nil {
		return model.ReviewResult{}, fmt.Errorf("parsing reviewed_at: %w", err)
	}
	r.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.ReviewResult{}, fmt.Errorf("parsing created_at: %w", err)
	}

	return r, nil
}

// createReviewResult inserts a new review result and returns the created
// entity. Persists release_id + source_sha to mirror the host's
// internal/storage/sqlite/review_results.go createReviewResult. release_id
// is stored as NULL when empty so the idx_review_results_release index
// ignores legacy task-only rows; source_sha defaults to ” for callers
// that don't fingerprint inputs.
func createReviewResult(ctx context.Context, q querier, p model.CreateReviewResult) (*model.ReviewResult, error) {
	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating review result: %w", err)
	}
	now := formatTime(time.Now())

	var releaseID any
	if p.ReleaseID != "" {
		releaseID = p.ReleaseID
	}

	var taskID any
	if p.TaskID != "" {
		taskID = p.TaskID
	}
	_, err = q.ExecContext(ctx,
		`INSERT INTO review_results (id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at, evidence_json)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, taskID, releaseID, p.ReviewType, p.Verdict, p.FindingsJSON, p.SourceSHA, now, now, p.EvidenceJSON,
	)
	if err != nil {
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("task %s: %w", p.TaskID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("creating review result: %w", err)
	}

	return getReviewResult(ctx, q, id)
}

// getReviewResult retrieves a single review result by ID.
// Returns model.ErrNotFound if no result exists with the given ID.
func getReviewResult(ctx context.Context, q querier, id string) (*model.ReviewResult, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at, evidence_json
		 FROM review_results WHERE id = ?`,
		id,
	)

	r, err := scanReviewResult(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("review result %s: %w", id, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting review result %s: %w", id, err)
	}

	return &r, nil
}

// getLatestReviewResult returns the most-recent review for a given
// (release_id, review_type) pair. Returns (nil, nil) when no review
// exists so callers (e.g. the release_shipped gate) can distinguish
// "no evidence found" from "lookup errored".
func getLatestReviewResult(ctx context.Context, q querier, releaseID, reviewType string) (*model.ReviewResult, error) {
	order := "created_at DESC, id DESC"
	if reviewType == model.ReviewTypeCode {
		order = "rowid DESC"
	}
	row := q.QueryRowContext(ctx,
		`SELECT id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at, evidence_json
		 FROM review_results
		 WHERE release_id = ? AND review_type = ?
		 ORDER BY `+order+`
		 LIMIT 1`,
		releaseID, reviewType,
	)

	r, err := scanReviewResult(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("getting latest review result (release=%s type=%s): %w", releaseID, reviewType, err)
	}
	return &r, nil
}

// listReviewResults returns review results matching the given filter.
// Supports ReleaseID filter so callers can scope by release-id alongside
// the existing task_id / review_type filters; mirrors the host's
// internal/storage/sqlite/review_results.go listReviewResults filter shape.
func listReviewResults(ctx context.Context, q querier, filter storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	query := `SELECT id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at, evidence_json FROM review_results`
	var args []any
	var conditions []string

	if filter.TaskID != "" {
		conditions = append(conditions, "task_id = ?")
		args = append(args, filter.TaskID)
	}

	if filter.ReleaseID != "" {
		conditions = append(conditions, "release_id = ?")
		args = append(args, filter.ReleaseID)
	}

	if filter.ReviewType != "" {
		conditions = append(conditions, "review_type = ?")
		args = append(args, filter.ReviewType)
	}

	// id (immutable primary key) breaks created_at ties so paginated
	// pages stay stable; direction matches created_at DESC. This is
	// the list path; the latest-result path already tiebreaks on id DESC.
	return finishListOrdered(ctx, q, query, conditions, args,
		" ORDER BY created_at DESC, id DESC", filter.Limit, filter.Offset,
		listLabels{singular: "review result", plural: "review results"}, scanReviewResult)
}

// CreateReviewResult creates a review result. No JSON export is performed
// because review results are a cache of AI service output, not user-created
// project data. They can be regenerated on demand.
func (s *SQLiteStore) CreateReviewResult(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error) {
	return createReviewResult(ctx, s.db, p)
}

func (s *SQLiteStore) GetReviewResult(ctx context.Context, id string) (*model.ReviewResult, error) {
	return getReviewResult(ctx, s.db, id)
}

// GetLatestReviewResult returns the most-recent review for a given
// (release_id, review_type) pair. Used by the release_shipped gate.
func (s *SQLiteStore) GetLatestReviewResult(ctx context.Context, releaseID, reviewType string) (*model.ReviewResult, error) {
	return getLatestReviewResult(ctx, s.db, releaseID, reviewType)
}

func (s *SQLiteStore) ListReviewResults(ctx context.Context, filter storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	return listReviewResults(ctx, s.db, filter)
}

// CreateReviewResult creates a review result within a transaction. No JSON
// export is performed because review results are cached AI output, not project
// data.
func (t *txStore) CreateReviewResult(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error) {
	return createReviewResult(ctx, t.tx, p)
}

func (t *txStore) GetReviewResult(ctx context.Context, id string) (*model.ReviewResult, error) {
	return getReviewResult(ctx, t.tx, id)
}

func (t *txStore) GetLatestReviewResult(ctx context.Context, releaseID, reviewType string) (*model.ReviewResult, error) {
	return getLatestReviewResult(ctx, t.tx, releaseID, reviewType)
}

func (t *txStore) ListReviewResults(ctx context.Context, filter storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	return listReviewResults(ctx, t.tx, filter)
}
