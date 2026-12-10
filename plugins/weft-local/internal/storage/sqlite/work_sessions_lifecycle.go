package sqlite

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// activeTaskSessions materializes candidates before the transaction mutates them.
func (t *txStore) activeTaskSessions(ctx context.Context, taskID string) ([]model.WorkSession, error) {
	rows, err := t.tx.QueryContext(ctx, "SELECT "+workSessionColumns+" FROM work_sessions WHERE task_id=? AND status='active' ORDER BY created_at DESC,id DESC", taskID)
	if err != nil {
		return nil, err
	}
	var sessions []model.WorkSession
	for rows.Next() {
		ws, scanErr := scanWorkSession(rows)
		if scanErr != nil {
			closeErr := rows.Close()
			return nil, fmt.Errorf("scan session: %w; close: %v", scanErr, closeErr)
		}
		sessions = append(sessions, ws)
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return sessions, nil
}
func (t *txStore) closeTaskWorkSessions(ctx context.Context, taskID string, status model.TaskStatus) error {
	// The task-execution adapter closes only its attached session in the same
	// writer; task-wide cascades must not close unrelated/manual sessions.
	if p := t.dispatchMutation; p != nil && p.authority != nil && p.authority.operation == taskID {
		return nil
	}
	var disposition model.WorkSessionStatus
	switch status {
	case model.TaskStatusCompleted, model.TaskStatusBlocked, model.TaskStatusEscalated:
		disposition = model.WorkSessionStatusEnded
	case model.TaskStatusCancelled:
		disposition = model.WorkSessionStatusCancelled
	default:
		return nil
	}
	sessions, err := t.activeTaskSessions(ctx, taskID)
	if err != nil {
		return err
	}
	for _, ws := range sessions {
		protected, err := dispatchSessionProtected(ctx, t.tx, ws.ID)
		if err != nil {
			return err
		}
		if protected {
			continue
		}
		terminal := disposition
		reason := "task_" + string(status)
		if status == model.TaskStatusEscalated && ws.ExecutionSource == "daemon.redispatch" && ws.Metadata["lease_execution_id"] == "" {
			terminal = model.WorkSessionStatusAbandoned
			reason = "submission_abandoned"
		}
		if _, err := t.EndWorkSession(ctx, ws.ID, model.EndWorkSession{Status: terminal, Metadata: map[string]string{"terminal_reason": reason}}); err != nil {
			return fmt.Errorf("close task work session: %w", err)
		}
	}
	return nil
}
