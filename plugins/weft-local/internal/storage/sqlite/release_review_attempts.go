package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.ReleaseReviewStore = (*SQLiteStore)(nil)
var _ storage.ReleaseReviewStore = (*txStore)(nil)

const releaseReviewAttemptColumns = `sequence, attempt_id, project_id, release_id, slot, owner_plugin_id, owner_source, owner_component, adapter_version, config_sha256, policy_sha256, request_sha256, input_digest, state, result_id, reused_from, created_at, updated_at, request_json`

func scanReleaseReviewAttempt(s scanner) (model.ReleaseReviewAttempt, error) {
	var a model.ReleaseReviewAttempt
	var resultID, requestJSON sql.NullString
	var createdAt, updatedAt string
	if err := s.Scan(
		&a.Sequence, &a.AttemptID, &a.ProjectID, &a.ReleaseID, &a.Slot,
		&a.OwnerPluginID, &a.OwnerSource, &a.OwnerComponent,
		&a.AdapterVersion, &a.ConfigSHA256, &a.PolicySHA256, &a.RequestSHA256,
		&a.InputDigest, &a.State, &resultID, &a.ReusedFrom, &createdAt, &updatedAt, &requestJSON,
	); err != nil {
		return model.ReleaseReviewAttempt{}, err
	}
	a.ResultID = resultID.String
	if requestJSON.Valid {
		a.RequestJSON = []byte(requestJSON.String)
	}
	var err error
	if a.CreatedAt, err = timefmt.Parse(createdAt); err != nil {
		return model.ReleaseReviewAttempt{}, fmt.Errorf("parsing release review attempt created_at: %w", err)
	}
	if a.UpdatedAt, err = timefmt.Parse(updatedAt); err != nil {
		return model.ReleaseReviewAttempt{}, fmt.Errorf("parsing release review attempt updated_at: %w", err)
	}
	return a, nil
}

func getReleaseReviewAttempt(ctx context.Context, q querier, attemptID string) (*model.ReleaseReviewAttempt, error) {
	row := q.QueryRowContext(ctx,
		`SELECT `+releaseReviewAttemptColumns+` FROM release_review_attempts WHERE attempt_id = ?`, attemptID)
	a, err := scanReleaseReviewAttempt(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("release review attempt %s: %w", attemptID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting release review attempt %s: %w", attemptID, err)
	}
	return &a, nil
}

func admitReleaseReviewAttempt(ctx context.Context, q querier, p model.AdmitReleaseReviewAttempt) (*model.ReleaseReviewAttempt, error) {
	if p.ProjectID == "" || p.ReleaseID == "" || p.Slot == "" || p.OwnerPluginID == "" || p.OwnerSource == "" || p.OwnerComponent == "" {
		return nil, errors.New("release review attempt requires project, release, slot and owner tuple")
	}
	attemptID, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating release review attempt: %w", err)
	}
	now := formatTime(time.Now())
	_, err = q.ExecContext(ctx,
		`INSERT INTO release_review_attempts (attempt_id, project_id, release_id, slot, owner_plugin_id, owner_source, owner_component, adapter_version, config_sha256, policy_sha256, request_sha256, input_digest, state, result_id, reused_from, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', 'admitted', NULL, '', ?, ?)`,
		attemptID, p.ProjectID, p.ReleaseID, p.Slot, p.OwnerPluginID, p.OwnerSource, p.OwnerComponent,
		p.AdapterVersion, p.ConfigSHA256, p.PolicySHA256, now, now,
	)
	if err != nil {
		return nil, fmt.Errorf("admitting release review attempt: %w", err)
	}
	return getReleaseReviewAttempt(ctx, q, attemptID)
}

// bindReleaseReviewAttemptScope resolves the scope exactly once. The CAS
// requires the admitted, unbound state; a second bind or a missing attempt
// refuses. The canonical request JSON is stored verbatim and must hash to the
// supplied request digest; the store never re-encodes it.
func bindReleaseReviewAttemptScope(ctx context.Context, q querier, attemptID string, requestJSON []byte, requestSHA256 string) (*model.ReleaseReviewAttempt, error) {
	if len(requestJSON) == 0 {
		return nil, errors.New("release review attempt scope requires the canonical request JSON")
	}
	if requestSHA256 == "" {
		return nil, errors.New("release review attempt scope requires a request digest")
	}
	sum := sha256.Sum256(requestJSON)
	if hex.EncodeToString(sum[:]) != requestSHA256 {
		return nil, errors.New("release review attempt request JSON does not hash to its request digest")
	}
	now := formatTime(time.Now())
	res, err := q.ExecContext(ctx,
		`UPDATE release_review_attempts SET input_digest = ?, request_sha256 = ?, request_json = ?, state = 'bound', updated_at = ?
		 WHERE attempt_id = ? AND state = 'admitted' AND input_digest = ''`,
		requestSHA256, requestSHA256, string(requestJSON), now, attemptID)
	if err != nil {
		return nil, fmt.Errorf("binding release review attempt scope: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("binding release review attempt scope: %w", err)
	}
	if affected != 1 {
		return nil, fmt.Errorf("release review attempt %s is not an admitted, unbound attempt", attemptID)
	}
	return getReleaseReviewAttempt(ctx, q, attemptID)
}

// finalizeReleaseReviewAttempt appends one taskless review_results row and links
// it once. The CAS on state and result_id means a second finalize and an
// overwrite of an earlier verdict both refuse.
func finalizeReleaseReviewAttempt(ctx context.Context, q querier, p model.FinalizeReleaseReviewAttempt) (*model.ReviewResult, error) {
	if p.AttemptID == "" || p.Verdict == "" {
		return nil, errors.New("release review finalize requires attempt and verdict")
	}
	resultID, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("creating release review result: %w", err)
	}
	now := formatTime(time.Now())

	// Resolve the attempt before inserting: the result_id foreign key means the
	// review_results row must exist before the link is written.
	var releaseID, state string
	var existing sql.NullString
	if err := q.QueryRowContext(ctx,
		`SELECT release_id, state, result_id FROM release_review_attempts WHERE attempt_id = ?`, p.AttemptID,
	).Scan(&releaseID, &state, &existing); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("release review attempt %s: %w", p.AttemptID, model.ErrNotFound)
		}
		return nil, fmt.Errorf("reading release review attempt: %w", err)
	}
	if state != model.ReleaseReviewAttemptBound || existing.Valid {
		return nil, fmt.Errorf("release review attempt %s is not a bound, unfinalized attempt", p.AttemptID)
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO review_results (id, task_id, release_id, review_type, verdict, findings_json, source_sha, reviewed_at, created_at, evidence_json)
		 VALUES (?, NULL, ?, 'code', ?, ?, ?, ?, ?, ?)`,
		resultID, releaseID, p.Verdict, p.FindingsJSON, p.SourceSHA, now, now, p.EvidenceJSON,
	); err != nil {
		return nil, fmt.Errorf("publishing release review result: %w", err)
	}
	// The CAS keeps the link single-owner even if a producer slipped past the
	// pre-check; a zero-row update rolls the whole finalize back.
	res, err := q.ExecContext(ctx,
		`UPDATE release_review_attempts SET state = 'finalized', result_id = ?, reused_from = ?, updated_at = ?
		 WHERE attempt_id = ? AND state = 'bound' AND result_id IS NULL`,
		resultID, p.ReusedFrom, now, p.AttemptID)
	if err != nil {
		return nil, fmt.Errorf("finalizing release review attempt: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("finalizing release review attempt: %w", err)
	}
	if affected != 1 {
		return nil, fmt.Errorf("release review attempt %s is not a bound, unfinalized attempt", p.AttemptID)
	}
	return getReviewResult(ctx, q, resultID)
}

func latestReleaseReviewAttempt(ctx context.Context, q querier, releaseID, slot string) (*model.ReleaseReviewAttempt, error) {
	if releaseID == "" || slot == "" {
		return nil, nil
	}
	row := q.QueryRowContext(ctx,
		`SELECT `+releaseReviewAttemptColumns+` FROM release_review_attempts
		 WHERE release_id = ? AND slot = ? ORDER BY sequence DESC LIMIT 1`, releaseID, slot)
	a, err := scanReleaseReviewAttempt(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("getting latest release review attempt: %w", err)
	}
	return &a, nil
}

// findCompletedReleaseReviewResult returns the linked result only for the
// latest attempt for the slot and only when it is finalized with the same input
// digest. A newer unfinished attempt or a different digest returns nil.
func findCompletedReleaseReviewResult(ctx context.Context, q querier, releaseID, slot, inputDigest string) (*model.ReviewResult, error) {
	if releaseID == "" || slot == "" || inputDigest == "" {
		return nil, nil
	}
	latest, err := latestReleaseReviewAttempt(ctx, q, releaseID, slot)
	if err != nil || latest == nil {
		return nil, err
	}
	if latest.State != model.ReleaseReviewAttemptFinalized || latest.ResultID == "" || latest.InputDigest != inputDigest {
		return nil, nil
	}
	return getReviewResult(ctx, q, latest.ResultID)
}

func (s *SQLiteStore) AdmitReleaseReviewAttempt(ctx context.Context, p model.AdmitReleaseReviewAttempt) (*model.ReleaseReviewAttempt, error) {
	return admitReleaseReviewAttempt(ctx, s.db, p)
}

func (s *SQLiteStore) BindReleaseReviewAttemptScope(ctx context.Context, attemptID string, requestJSON []byte, requestSHA256 string) (*model.ReleaseReviewAttempt, error) {
	return bindReleaseReviewAttemptScope(ctx, s.db, attemptID, requestJSON, requestSHA256)
}

// FinalizeReleaseReviewAttempt runs the link and append in one deferred
// transaction so a partial finalize cannot publish a result without the link.
func (s *SQLiteStore) FinalizeReleaseReviewAttempt(ctx context.Context, p model.FinalizeReleaseReviewAttempt) (*model.ReviewResult, error) {
	var row *model.ReviewResult
	err := s.ownTx(ctx, func(store storage.Store) error {
		tx, ok := store.(*txStore)
		if !ok {
			return errors.New("release review finalize requires the SQLite transaction store")
		}
		var err error
		row, err = finalizeReleaseReviewAttempt(ctx, tx.tx, p)
		return err
	})
	return row, err
}

func (s *SQLiteStore) LatestReleaseReviewAttempt(ctx context.Context, releaseID, slot string) (*model.ReleaseReviewAttempt, error) {
	return latestReleaseReviewAttempt(ctx, s.db, releaseID, slot)
}

// latestReleaseReviewAttempts returns the highest-sequence attempt for each
// slot of one release, ordered by slot. It is the read half of the releases get
// view: one row per reviewer slot, including an unfinished latest attempt.
func latestReleaseReviewAttempts(ctx context.Context, q querier, releaseID string) ([]model.ReleaseReviewAttempt, error) {
	if releaseID == "" {
		return []model.ReleaseReviewAttempt{}, nil
	}
	rows, err := q.QueryContext(ctx,
		`SELECT `+releaseReviewAttemptColumns+` FROM release_review_attempts
		 WHERE release_id = ? AND sequence IN (
		     SELECT MAX(sequence) FROM release_review_attempts WHERE release_id = ? GROUP BY slot
		 )
		 ORDER BY slot`, releaseID, releaseID)
	if err != nil {
		return nil, fmt.Errorf("listing latest release review attempts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []model.ReleaseReviewAttempt{}
	for rows.Next() {
		a, err := scanReleaseReviewAttempt(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning latest release review attempt: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing latest release review attempts: %w", err)
	}
	return out, nil
}

// LatestReleaseReviewAttempts returns the highest-sequence attempt for each
// slot of one release, ordered by slot.
func (s *SQLiteStore) LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error) {
	return latestReleaseReviewAttempts(ctx, s.db, releaseID)
}

// LatestReleaseReviewAttempts is the transaction-store form of the required
// ReleaseStore read. The deploy path and the releases get view can therefore
// read attempts from inside an open transaction.
func (t *txStore) LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error) {
	return latestReleaseReviewAttempts(ctx, t.tx, releaseID)
}

func (s *SQLiteStore) FindCompletedReleaseReviewResult(ctx context.Context, releaseID, slot, inputDigest string) (*model.ReviewResult, error) {
	return findCompletedReleaseReviewResult(ctx, s.db, releaseID, slot, inputDigest)
}

func (t *txStore) AdmitReleaseReviewAttempt(ctx context.Context, p model.AdmitReleaseReviewAttempt) (*model.ReleaseReviewAttempt, error) {
	return admitReleaseReviewAttempt(ctx, t.tx, p)
}

func (t *txStore) BindReleaseReviewAttemptScope(ctx context.Context, attemptID string, requestJSON []byte, requestSHA256 string) (*model.ReleaseReviewAttempt, error) {
	return bindReleaseReviewAttemptScope(ctx, t.tx, attemptID, requestJSON, requestSHA256)
}

func (t *txStore) FinalizeReleaseReviewAttempt(ctx context.Context, p model.FinalizeReleaseReviewAttempt) (*model.ReviewResult, error) {
	return finalizeReleaseReviewAttempt(ctx, t.tx, p)
}

func (t *txStore) LatestReleaseReviewAttempt(ctx context.Context, releaseID, slot string) (*model.ReleaseReviewAttempt, error) {
	return latestReleaseReviewAttempt(ctx, t.tx, releaseID, slot)
}

func (t *txStore) FindCompletedReleaseReviewResult(ctx context.Context, releaseID, slot, inputDigest string) (*model.ReviewResult, error) {
	return findCompletedReleaseReviewResult(ctx, t.tx, releaseID, slot, inputDigest)
}
