package sqlite

import (
	"context"
	"strings"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.DispatchWorkSessionStore = (*SQLiteStore)(nil)

func dispatchMetadata(input map[string]string) map[string]string {
	out := make(map[string]string, len(input))
	for key, value := range input {
		if !strings.HasPrefix(key, "lease_") && !strings.HasPrefix(key, "terminal_") && key != "previous_work_session_id" {
			out[key] = value
		}
	}
	return out
}
func supersededStatus(metadata map[string]string) model.WorkSessionStatus {
	if metadata["lease_execution_id"] != "" {
		return model.WorkSessionStatusRevoked
	}
	return model.WorkSessionStatusAbandoned
}
func (s *SQLiteStore) BeginDispatchWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, bool, error) {
	var ws *model.WorkSession
	var resumed bool
	err := s.ownTx(ctx, func(store storage.Store) error {
		var err error
		ws, resumed, err = store.(*txStore).BeginDispatchWorkSession(ctx, p)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return ws, resumed, nil
}
func (t *txStore) BeginDispatchWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, bool, error) {
	if err := storage.ValidateBeginWorkSession(p); err != nil {
		return nil, false, err
	}
	// Even an empty scope must take the writer before selecting candidates.
	if _, err := t.tx.ExecContext(ctx, "UPDATE work_sessions SET updated_at=updated_at WHERE task_id=? AND repo_root=? AND status='active'", p.TaskID, p.RepoRoot); err != nil {
		return nil, false, err
	}
	var owned int
	if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_session_reservations r JOIN work_sessions w ON w.id=r.session_id WHERE r.task_id=? AND r.repo_root=? AND (r.state IN ('reserved','bound') OR (r.state='transferred' AND w.status='active'))`, p.TaskID, p.RepoRoot).Scan(&owned); err != nil {
		return nil, false, err
	}
	if owned != 0 {
		return nil, false, reservationConflict(daemonproto.ErrorKindSessionReserved)
	}

	all, err := t.activeTaskSessions(ctx, p.TaskID)
	if err != nil {
		return nil, false, err
	}
	var candidates []model.WorkSession
	for _, ws := range all {
		if ws.RepoRoot == p.RepoRoot && model.IsManagedDispatchSource(ws.ExecutionSource) {
			candidates = append(candidates, ws)
		}
	}
	var keep *model.WorkSession
	for i := range candidates {
		ws := &candidates[i]
		if p.ExecutionSource == "daemon.redispatch" {
			if p.Metadata["escalation_id"] != "" && ws.ExecutionSource == p.ExecutionSource && ws.Metadata["escalation_id"] == p.Metadata["escalation_id"] {
				keep = ws
				break
			}
		} else {
			keep = ws
			break
		}
	}
	for _, ws := range candidates {
		if keep != nil && ws.ID == keep.ID {
			continue
		}
		if _, err := t.EndWorkSession(ctx, ws.ID, model.EndWorkSession{Status: supersededStatus(ws.Metadata), Metadata: map[string]string{"terminal_reason": "superseded"}}); err != nil {
			return nil, false, err
		}
	}
	metadata := dispatchMetadata(p.Metadata)
	if keep != nil {
		if err := t.MergeWorkSessionMetadata(ctx, keep.ID, metadata); err != nil {
			return nil, false, err
		}
		ws, err := t.GetWorkSession(ctx, keep.ID)
		if err != nil {
			return nil, false, err
		}
		t.maybeExport("work_sessions", ws.ID, ws)
		return ws, true, nil
	}
	if len(candidates) > 0 {
		metadata["previous_work_session_id"] = candidates[0].ID
	}
	p.Metadata = metadata
	ws, err := t.BeginWorkSession(ctx, p)
	return ws, false, err
}
