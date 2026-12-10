package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func mergeWorkSessionMetadata(ctx context.Context, db querier, id string, metadata map[string]string) error {
	current, err := getWorkSession(ctx, db, id)
	if err != nil {
		return err
	}
	if current.Status != model.WorkSessionStatusActive {
		return model.ErrConflict
	}
	if current.Metadata == nil {
		current.Metadata = map[string]string{}
	}
	for k, v := range metadata {
		current.Metadata[k] = v
	}
	raw, err := json.Marshal(current.Metadata)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `UPDATE work_sessions SET metadata_json=?,updated_at=? WHERE id=? AND status='active' AND updated_at=? AND NOT EXISTS(SELECT 1 FROM dispatch_session_reservations r WHERE r.session_id=work_sessions.id AND r.state IN ('reserved','bound'))`, string(raw), formatTime(time.Now()), id, formatTime(current.UpdatedAt))
	if err != nil {
		return err
	}
	return requireRowsAffected(result, "bind work session", fmt.Errorf("work session %s: %w", id, model.ErrConflict))
}
func (s *SQLiteStore) MergeWorkSessionMetadata(ctx context.Context, id string, m map[string]string) error {
	return mergeWorkSessionMetadata(ctx, s.db, id, m)
}
func (t *txStore) MergeWorkSessionMetadata(ctx context.Context, id string, m map[string]string) error {
	return mergeWorkSessionMetadata(ctx, t.tx, id, m)
}
