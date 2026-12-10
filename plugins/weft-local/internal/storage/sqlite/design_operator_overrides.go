package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func (s *SQLiteStore) GetDesignOperatorOverride(ctx context.Context, designID, applied string) (*model.DesignOperatorOverride, error) {
	return getDesignOperatorOverride(ctx, s.db, designID, applied)
}

func (t *txStore) GetDesignOperatorOverride(ctx context.Context, designID, applied string) (*model.DesignOperatorOverride, error) {
	return getDesignOperatorOverride(ctx, t.tx, designID, applied)
}

func getDesignOperatorOverride(ctx context.Context, q querier, designID, applied string) (*model.DesignOperatorOverride, error) {
	row := q.QueryRowContext(ctx, `SELECT id,task_id,design_id,approved_by,reason,operator_principal,authority_rule,
		content_sha,design_updated_at,applied_updated_at,created_at FROM design_operator_overrides
		WHERE design_id=? AND applied_updated_at=?`, designID, applied)
	var r model.DesignOperatorOverride
	err := row.Scan(&r.ID, &r.TaskID, &r.DesignID, &r.ApprovedBy, &r.Reason, &r.OperatorPrincipal, &r.AuthorityRule,
		&r.DesignRevision.ContentSHA, &r.DesignRevision.DesignUpdatedAt, &r.AppliedDesignUpdatedAt, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading design override: %w", err)
	}
	return &r, nil
}

func (t *txStore) FenceDesignOperatorOverride(ctx context.Context) error {
	// Enter the writer transaction before inspecting either the artifact or
	// dispatch reservations. Both authorities serialize on this same writer.
	_, err := t.tx.ExecContext(ctx, "UPDATE designs SET id=id WHERE 0")
	return err
}

func (t *txStore) CheckDesignOperatorOverrideDispatchHold(ctx context.Context, taskID string) error {
	count, err := competingDispatchTaskHolds(ctx, t.tx, taskID, dispatchAuthority{})
	if err != nil {
		return fmt.Errorf("checking dispatch ownership: %w", err)
	}
	if count != 0 {
		return model.ErrConflict
	}
	return nil
}

func (t *txStore) CreateDesignOperatorOverride(ctx context.Context, record model.DesignOperatorOverride) (*model.DesignOperatorOverride, error) {
	record.CreatedAt = formatTime(time.Now())
	_, err := t.tx.ExecContext(ctx, `INSERT INTO design_operator_overrides
		(id,task_id,design_id,approved_by,reason,operator_principal,authority_rule,content_sha,design_updated_at,applied_updated_at,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, record.ID, record.TaskID, record.DesignID, record.ApprovedBy, record.Reason,
		record.OperatorPrincipal, record.AuthorityRule, record.DesignRevision.ContentSHA, record.DesignRevision.DesignUpdatedAt,
		record.AppliedDesignUpdatedAt, record.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("recording design override audit: %w", err)
	}
	return &record, nil
}

func (t *txStore) RestoreHistoricalDesign(ctx context.Context, id string, update model.UpdateDesign) (*model.Design, error) {
	return t.updateDesign(ctx, id, update)
}

func (t *txStore) ApplyDesignApproval(ctx context.Context, id string, expected time.Time, reviewedAt *time.Time) (*model.Design, error) {
	approved := string(model.DesignStatusApproved)
	return t.updateDesign(ctx, id, model.UpdateDesign{Status: &approved, ReviewedAt: reviewedAt, ExpectedUpdatedAt: &expected})
}
