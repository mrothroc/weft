package sqlite

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var (
	_ storage.DesignAttestationTransactionStore = (*SQLiteStore)(nil)
	_ storage.DesignAttestationReader           = (*SQLiteStore)(nil)
	_ storage.DesignAttestationReader           = (*txStore)(nil)
	_ storage.DesignAttestationWriter           = (*txStore)(nil)
	_ storage.DesignApprovalGrandfatherReader   = (*SQLiteStore)(nil)
	_ storage.DesignApprovalGrandfatherReader   = (*txStore)(nil)
	_ storage.DesignAttestationContextReader    = (*SQLiteStore)(nil)
	_ storage.DesignAttestationContextReader    = (*txStore)(nil)
)

const attestationColumns = `sequence,id,task_id,design_id,structural_review_id,reviewer_id,reviewer_kind,verdict,findings_json,design_content_sha,design_updated_at,applied_design_updated_at,design_author,task_claimant,created_at`

func (s *SQLiteStore) WithDesignAttestationTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.WithTx(ctx, func(tx storage.Store) error {
		return fn(tx)
	})
}

func (s *SQLiteStore) GetDesignAttestation(ctx context.Context, id string) (*model.DesignAttestation, error) {
	return getDesignAttestation(ctx, s.db, "id", id)
}
func (t *txStore) GetDesignAttestation(ctx context.Context, id string) (*model.DesignAttestation, error) {
	return getDesignAttestation(ctx, t.tx, "id", id)
}
func (s *SQLiteStore) GetLatestDesignAttestation(ctx context.Context, design string) (*model.DesignAttestation, error) {
	return getDesignAttestation(ctx, s.db, "design_id", design)
}
func (t *txStore) GetLatestDesignAttestation(ctx context.Context, design string) (*model.DesignAttestation, error) {
	return getDesignAttestation(ctx, t.tx, "design_id", design)
}
func (s *SQLiteStore) ListDesignAttestations(ctx context.Context, f storage.DesignAttestationFilter) ([]model.DesignAttestation, error) {
	return listDesignAttestations(ctx, s.db, f)
}
func (t *txStore) ListDesignAttestations(ctx context.Context, f storage.DesignAttestationFilter) ([]model.DesignAttestation, error) {
	return listDesignAttestations(ctx, t.tx, f)
}

func requiredEvidenceID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("evidence ID is required: %w", model.ErrInvalid)
	}
	return nil
}

func validateDesignRevision(revision model.DesignRevision) error {
	raw, err := hex.DecodeString(revision.ContentSHA)
	if err != nil || len(raw) != 32 || strings.ToLower(revision.ContentSHA) != revision.ContentSHA {
		return fmt.Errorf("design revision requires lowercase SHA-256: %w", model.ErrInvalid)
	}
	return validateEvidenceTimestamp(revision.DesignUpdatedAt)
}

func validateEvidenceTimestamp(value string) error {
	timestamp, err := timefmt.Parse(value)
	if err != nil || timefmt.Format(timestamp) != value {
		return fmt.Errorf("evidence timestamp must use the canonical encoding: %w", model.ErrInvalid)
	}
	return nil
}

func scanDesignAttestation(row scanner) (model.DesignAttestation, error) {
	var result model.DesignAttestation
	var findings string
	err := row.Scan(&result.Sequence, &result.ID, &result.TaskID, &result.DesignID, &result.StructuralReviewID,
		&result.ReviewerID, &result.ReviewerKind, &result.Verdict, &findings, &result.DesignRevision.ContentSHA,
		&result.DesignRevision.DesignUpdatedAt, &result.AppliedDesignUpdatedAt, &result.DesignAuthor, &result.TaskClaimant, &result.CreatedAt)
	if err != nil {
		return result, err
	}
	if err := json.Unmarshal([]byte(findings), &result.Findings); err != nil || result.Findings == nil {
		return result, fmt.Errorf("attestation findings must be a JSON array: %w", model.ErrInvalid)
	}
	if err := validateDesignRevision(result.DesignRevision); err != nil {
		return result, err
	}
	for _, value := range []string{result.AppliedDesignUpdatedAt, result.CreatedAt} {
		if err := validateEvidenceTimestamp(value); err != nil {
			return result, err
		}
	}
	return result, nil
}

func getDesignAttestation(ctx context.Context, q querier, column, id string) (*model.DesignAttestation, error) {
	if err := requiredEvidenceID(id); err != nil {
		return nil, err
	}
	// column is chosen only by the fixed internal call sites above.
	result, err := scanDesignAttestation(q.QueryRowContext(ctx, `SELECT `+attestationColumns+` FROM design_review_attestations WHERE `+column+`=? ORDER BY sequence DESC LIMIT 1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("design attestation: %w", model.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading design attestation: %w", err)
	}
	return &result, nil
}

func listDesignAttestations(ctx context.Context, q querier, f storage.DesignAttestationFilter) ([]model.DesignAttestation, error) {
	if strings.TrimSpace(f.TaskID) == "" && strings.TrimSpace(f.DesignID) == "" {
		return nil, fmt.Errorf("task or design scope is required: %w", model.ErrInvalid)
	}
	if f.Limit < 0 || f.Offset < 0 {
		return nil, fmt.Errorf("negative attestation pagination: %w", model.ErrInvalid)
	}
	var conditions []string
	var args []any
	if f.TaskID != "" {
		conditions = append(conditions, "task_id=?")
		args = append(args, f.TaskID)
	}
	if f.DesignID != "" {
		conditions = append(conditions, "design_id=?")
		args = append(args, f.DesignID)
	}
	return finishListOrdered(ctx, q, `SELECT `+attestationColumns+` FROM design_review_attestations`, conditions, args,
		` ORDER BY sequence DESC`, f.Limit, f.Offset, labels("design attestation"), scanDesignAttestation)
}

func (t *txStore) CreateDesignAttestation(ctx context.Context, p model.DesignAttestation) (*model.DesignAttestation, error) {
	for _, id := range []string{p.ID, p.TaskID, p.DesignID, p.StructuralReviewID, p.ReviewerID} {
		if err := requiredEvidenceID(id); err != nil {
			return nil, err
		}
	}
	if err := validateDesignRevision(p.DesignRevision); err != nil {
		return nil, err
	}
	if err := validateEvidenceTimestamp(p.AppliedDesignUpdatedAt); err != nil {
		return nil, err
	}
	if p.ReviewerKind != "agent" && p.ReviewerKind != "human" {
		return nil, fmt.Errorf("invalid reviewer kind: %w", model.ErrInvalid)
	}
	if p.Verdict != model.DesignAttestationApproved && p.Verdict != model.DesignAttestationNeedsRevision {
		return nil, fmt.Errorf("invalid design attestation verdict: %w", model.ErrInvalid)
	}
	if p.Findings == nil {
		p.Findings = []pluginreview.Finding{}
	}
	if p.Verdict == model.DesignAttestationNeedsRevision && len(p.Findings) == 0 {
		return nil, fmt.Errorf("revision findings are required: %w", model.ErrInvalid)
	}
	findings, err := json.Marshal(p.Findings)
	if err != nil {
		return nil, err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO design_review_attestations
 (id,task_id,design_id,structural_review_id,reviewer_id,reviewer_kind,verdict,findings_json,design_content_sha,design_updated_at,applied_design_updated_at,design_author,task_claimant,created_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, p.ID, p.TaskID, p.DesignID, p.StructuralReviewID, p.ReviewerID, p.ReviewerKind, p.Verdict, string(findings),
		p.DesignRevision.ContentSHA, p.DesignRevision.DesignUpdatedAt, p.AppliedDesignUpdatedAt, p.DesignAuthor, p.TaskClaimant, formatTime(time.Now()))
	if err != nil {
		if isUniqueConstraintError(err) {
			return nil, fmt.Errorf("attestation or approved revision exists: %w", model.ErrConflict)
		}
		if isFKConstraintError(err) {
			return nil, fmt.Errorf("attestation artifact missing: %w", model.ErrNotFound)
		}
		return nil, fmt.Errorf("recording design attestation: %w", err)
	}
	return getDesignAttestation(ctx, t.tx, "id", p.ID)
}

func (s *SQLiteStore) GetDesignApprovalGrandfather(ctx context.Context, task string) (*model.DesignApprovalGrandfather, error) {
	return getDesignApprovalGrandfather(ctx, s.db, task)
}
func (t *txStore) GetDesignApprovalGrandfather(ctx context.Context, task string) (*model.DesignApprovalGrandfather, error) {
	return getDesignApprovalGrandfather(ctx, t.tx, task)
}

func getDesignApprovalGrandfather(ctx context.Context, q querier, task string) (*model.DesignApprovalGrandfather, error) {
	if err := requiredEvidenceID(task); err != nil {
		return nil, err
	}
	var result model.DesignApprovalGrandfather
	err := q.QueryRowContext(ctx, `SELECT task_id,design_id,approval_source,cutover_schema_version,legacy_review_id,design_content_sha,design_updated_at,design_author,task_status_at_cutover,task_updated_at_at_cutover,qualified_stage_log_id,grandfathered_at FROM design_approval_grandfathers WHERE task_id=?`, task).Scan(
		&result.TaskID, &result.DesignID, &result.ApprovalSource, &result.CutoverSchemaVersion, &result.LegacyReviewID,
		&result.DesignRevision.ContentSHA, &result.DesignRevision.DesignUpdatedAt, &result.DesignAuthor,
		&result.TaskStatusAtCutover, &result.TaskUpdatedAtAtCutover, &result.QualifiedStageLogID, &result.GrandfatheredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("grandfathered design approval: %w", model.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading grandfathered design approval: %w", err)
	}
	if err := validateDesignRevision(result.DesignRevision); err != nil {
		return nil, err
	}
	for _, value := range []string{result.TaskUpdatedAtAtCutover, result.GrandfatheredAt} {
		if err := validateEvidenceTimestamp(value); err != nil {
			return nil, err
		}
	}
	return &result, nil
}

func (s *SQLiteStore) GetDesignApprovalCutover(ctx context.Context) (*model.DesignApprovalCutover, error) {
	return getDesignApprovalCutover(ctx, s.db)
}
func (t *txStore) GetDesignApprovalCutover(ctx context.Context) (*model.DesignApprovalCutover, error) {
	return getDesignApprovalCutover(ctx, t.tx)
}

func getDesignApprovalCutover(ctx context.Context, q querier) (*model.DesignApprovalCutover, error) {
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT value FROM _weft_meta WHERE key=?`, designApprovalCutoverKey).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("design approval cutover: %w", model.ErrNotFound)
		}
		return nil, err
	}
	var cutover model.DesignApprovalCutover
	if err := json.Unmarshal([]byte(raw), &cutover); err != nil {
		return nil, fmt.Errorf("decoding design approval cutover: %w", err)
	}
	if cutover.Kind != "design_attestation_cutover" || cutover.Version != 1 || cutover.SchemaVersion != 58 ||
		(cutover.Mode != "fresh" && cutover.Mode != "upgrade") || cutover.EnrolledCount < 0 || (cutover.Mode == "fresh" && cutover.EnrolledCount != 0) {
		return nil, fmt.Errorf("invalid design approval cutover: %w", model.ErrInvalid)
	}
	if err := validateEvidenceTimestamp(cutover.CreatedAt); err != nil {
		return nil, err
	}
	return &cutover, nil
}

func (s *SQLiteStore) GetDesignCycleState(ctx context.Context, task string) (*model.DesignCycleState, error) {
	return getDesignCycleState(ctx, s.db, task)
}
func (t *txStore) GetDesignCycleState(ctx context.Context, task string) (*model.DesignCycleState, error) {
	return getDesignCycleState(ctx, t.tx, task)
}

func getDesignCycleState(ctx context.Context, q querier, task string) (*model.DesignCycleState, error) {
	if err := requiredEvidenceID(task); err != nil {
		return nil, err
	}
	var id string
	if err := q.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id=?`, task).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, model.ErrNotFound
		}
		return nil, err
	}
	var origin, started sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT
 (SELECT max(rowid) FROM task_status_log WHERE task_id=? AND to_status='needs_design' AND `+lifecycleHistoryPredicate+`),
 (SELECT max(rowid) FROM task_status_log WHERE task_id=? AND to_status='in_progress' AND `+lifecycleHistoryPredicate+`)`, task, task).Scan(&origin, &started)
	if err != nil {
		return nil, err
	}
	return &model.DesignCycleState{HasDesignOrigin: origin.Valid, ImplementationStarted: origin.Valid && started.Valid && started.Int64 > origin.Int64}, nil
}

func (s *SQLiteStore) GetLatestStructuralDesignReview(ctx context.Context, design string, revision model.DesignRevision) (*model.ReviewResult, error) {
	return getLatestStructuralDesignReview(ctx, s.db, design, revision)
}
func (t *txStore) GetLatestStructuralDesignReview(ctx context.Context, design string, revision model.DesignRevision) (*model.ReviewResult, error) {
	return getLatestStructuralDesignReview(ctx, t.tx, design, revision)
}

func getLatestStructuralDesignReview(ctx context.Context, q querier, design string, revision model.DesignRevision) (*model.ReviewResult, error) {
	if err := requiredEvidenceID(design); err != nil {
		return nil, err
	}
	if err := validateDesignRevision(revision); err != nil {
		return nil, err
	}
	artifact, err := getDesign(ctx, q, design)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT id,task_id,release_id,review_type,verdict,findings_json,source_sha,reviewed_at,created_at,evidence_json FROM review_results WHERE task_id=? AND review_type='design' ORDER BY rowid DESC`, artifact.TaskID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // Iteration/decoding errors are returned below.
	for rows.Next() {
		result, err := scanReviewResult(rows)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(result.EvidenceJSON) == "" {
			continue
		}
		kind, err := pluginreview.DecodeDesignEvidenceKind(result.EvidenceJSON)
		if err != nil {
			return nil, &pluginreview.DesignEvidenceError{Err: err}
		}
		if kind != "design_structural_review" {
			continue
		}
		receipt, err := pluginreview.DecodeStructuralDesignReceipt(result.EvidenceJSON)
		if err != nil {
			return nil, &pluginreview.DesignEvidenceError{Err: err}
		}
		if receipt.DesignID == design && receipt.ContentSHA == revision.ContentSHA && receipt.DesignUpdatedAt == revision.DesignUpdatedAt {
			return &result, nil
		}

	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("structural design receipt: %w", model.ErrNotFound)
}
