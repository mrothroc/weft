package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// workSessionColumns lists the columns selected by every scanWorkSession call.
// Column order MUST match the scan order in scanWorkSession.
const workSessionColumns = `id, agent_id, task_id, release_id, repo_root,
	baseline_git_sha, dirty_tree_hash, execution_source, status, metadata_json,
	started_at, ended_at, created_at, updated_at`

// scanWorkSession scans a session row from either *sql.Row or *sql.Rows.
func scanWorkSession(s scanner) (model.WorkSession, error) {
	var ws model.WorkSession
	var endedAt sql.NullString
	var metadataJSON string
	var startedAt, createdAt, updatedAt string

	err := s.Scan(
		&ws.ID, &ws.AgentID, &ws.TaskID, &ws.ReleaseID, &ws.RepoRoot,
		&ws.BaselineGitSHA, &ws.DirtyTreeHash, &ws.ExecutionSource, &ws.Status, &metadataJSON,
		&startedAt, &endedAt, &createdAt, &updatedAt,
	)
	if err != nil {
		return model.WorkSession{}, err
	}

	ws.StartedAt, err = time.Parse(time.RFC3339Nano, startedAt)
	if err != nil {
		return model.WorkSession{}, fmt.Errorf("parsing started_at %q: %w", startedAt, err)
	}
	ws.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.WorkSession{}, fmt.Errorf("parsing created_at %q: %w", createdAt, err)
	}
	ws.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return model.WorkSession{}, fmt.Errorf("parsing updated_at %q: %w", updatedAt, err)
	}
	if ws.EndedAt, err = parseNullTime(endedAt, "ended_at"); err != nil {
		return model.WorkSession{}, err
	}

	// Metadata: stored as JSON object string; empty/null normalize to nil map.
	if metadataJSON != "" && metadataJSON != "{}" {
		if err := json.Unmarshal([]byte(metadataJSON), &ws.Metadata); err != nil {
			return model.WorkSession{}, fmt.Errorf("decoding metadata_json: %w", err)
		}
	}

	return ws, nil
}

// beginWorkSession inserts a new active session and returns the hydrated row.
func beginWorkSession(ctx context.Context, db querier, p model.BeginWorkSession) (*model.WorkSession, error) {
	if err := storage.ValidateBeginWorkSession(p); err != nil {
		return nil, err
	}

	id, err := model.GenerateID()
	if err != nil {
		return nil, fmt.Errorf("BeginWorkSession: generating id: %w", err)
	}
	now := formatTime(time.Now())

	metadataJSON := "{}"
	if len(p.Metadata) > 0 {
		buf, mErr := json.Marshal(p.Metadata)
		if mErr != nil {
			return nil, fmt.Errorf("BeginWorkSession: encoding metadata: %w", mErr)
		}
		metadataJSON = string(buf)
	}

	predicate, authorityArgs := assertDispatchSessionBeginOwner(db, p.TaskID, p.RepoRoot)
	args := []any{id, p.AgentID, p.TaskID, p.ReleaseID, p.RepoRoot, p.BaselineGitSHA, p.DirtyTreeHash, p.ExecutionSource, metadataJSON, now, now, now, p.TaskID, p.RepoRoot, model.IsManagedDispatchSource(p.ExecutionSource), p.TaskID, p.TaskID}
	args = append(args, authorityArgs...)
	result, err := db.ExecContext(ctx,
		`INSERT INTO work_sessions
			(id, agent_id, task_id, release_id, repo_root,
			 baseline_git_sha, dirty_tree_hash, execution_source, status, metadata_json,
			 started_at, ended_at, created_at, updated_at)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ?, 'active', ?, ?, NULL, ?, ?
         WHERE NOT EXISTS(SELECT 1 FROM dispatch_session_reservations r WHERE r.task_id=? AND r.repo_root=? AND r.state IN ('reserved','bound') AND ?) AND (?='' OR EXISTS(SELECT 1 FROM (SELECT ? AS id) tasks WHERE `+predicate+`))`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("BeginWorkSession: insert: %w", decisionClaimError(err))
	}

	if err := requireRowsAffected(result, "begin work session", reservationConflict(daemonproto.ErrorKindSessionReserved)); err != nil {
		return nil, err
	}
	return getWorkSession(ctx, db, id)
}

// getWorkSession fetches a single session by ID.
func getWorkSession(ctx context.Context, db querier, id string) (*model.WorkSession, error) {
	row := db.QueryRowContext(ctx,
		"SELECT "+workSessionColumns+" FROM work_sessions WHERE id = ?", id,
	)
	ws, err := scanWorkSession(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("work session %s: %w", id, model.ErrNotFound)
		}
		return nil, fmt.Errorf("get work session %s: %w", id, err)
	}
	return &ws, nil
}

// listWorkSessions returns matching sessions, newest first by created_at, and
// applies AND-combined filters.
func listWorkSessions(ctx context.Context, db querier, filter storage.WorkSessionFilter) ([]model.WorkSession, error) {
	query := "SELECT " + workSessionColumns + " FROM work_sessions"
	var conditions []string
	var args []any

	if filter.AgentID != "" {
		conditions = append(conditions, "agent_id = ?")
		args = append(args, filter.AgentID)
	}
	if filter.TaskID != "" {
		conditions = append(conditions, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if filter.ReleaseID != "" {
		conditions = append(conditions, "release_id = ?")
		args = append(args, filter.ReleaseID)
	}
	if filter.RepoRoot != "" {
		conditions = append(conditions, "repo_root = ?")
		args = append(args, filter.RepoRoot)
	}
	if filter.Status != "" {
		conditions = append(conditions, "status = ?")
		args = append(args, filter.Status)
	}
	return finishListOrdered(ctx, db, query, conditions, args,
		" ORDER BY created_at DESC, id DESC", filter.Limit, filter.Offset,
		listLabels{singular: "work session", plural: "work sessions"}, scanWorkSession)
}

// endWorkSession transitions an active session to a terminal status using
// optimistic concurrency. Returns model.ErrConflict if the session is not
// currently active OR the row's updated_at has changed since the snapshot
// read at the start of the call (i.e. a concurrent writer raced us).
func endWorkSession(ctx context.Context, db querier, id string, p model.EndWorkSession) (*model.WorkSession, error) {
	if err := storage.ValidateEndWorkSession(p); err != nil {
		return nil, err
	}

	current, err := getWorkSession(ctx, db, id)
	if err != nil {
		return nil, err
	}
	// Optimistic-concurrency guard: refuse to transition out of a non-active state.
	if current.Status != model.WorkSessionStatusActive {
		return nil, fmt.Errorf("work session %s already in terminal status %q: %w", id, current.Status, model.ErrConflict)
	}

	// Merge before the optimistic UPDATE, so closure metadata and status
	// become visible together and a competing writer cannot lose fields.
	if current.Metadata == nil {
		current.Metadata = make(map[string]string)
	}
	for key, value := range p.Metadata {
		current.Metadata[key] = value
	}
	metadataJSON, err := json.Marshal(current.Metadata)
	if err != nil {
		return nil, fmt.Errorf("end work session %s: encoding metadata: %w", id, err)
	}
	now := formatTime(time.Now())
	oldUpdatedAt := formatTime(current.UpdatedAt)
	predicate, args := assertDispatchSessionOwner(dispatchOperationQuery(db, "session_end"))
	values := []any{p.Status, now, now, string(metadataJSON), id, oldUpdatedAt}
	values = append(values, args...)

	result, err := db.ExecContext(ctx,
		`UPDATE work_sessions
		 SET status = ?, ended_at = ?, updated_at = ?, metadata_json = ?
		 WHERE id = ? AND updated_at = ? AND status = 'active'
         AND NOT EXISTS(SELECT 1 FROM dispatch_session_reservations r WHERE r.session_id=work_sessions.id AND r.state IN ('reserved','bound')) AND `+predicate,
		values...,
	)
	if err != nil {
		return nil, fmt.Errorf("end work session %s: %w", id, err)
	}
	if err := requireRowsAffected(result,
		fmt.Sprintf("end work session %s: checking rows affected", id),
		fmt.Errorf("work session %s: %w", id, model.ErrConflict),
	); err != nil {
		return nil, err
	}

	return getWorkSession(ctx, db, id)
}

// --- SQLiteStore methods (top-level connection) ---

func (s *SQLiteStore) BeginWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, error) {
	ws, err := beginWorkSession(ctx, s.db, p)
	if err != nil {
		return nil, err
	}
	s.maybeExport("work_sessions", ws.ID, ws)
	return ws, nil
}

func (s *SQLiteStore) EndWorkSession(ctx context.Context, id string, p model.EndWorkSession) (*model.WorkSession, error) {
	ws, err := endWorkSession(ctx, s.db, id, p)
	if err != nil {
		return nil, err
	}
	s.maybeExport("work_sessions", ws.ID, ws)
	return ws, nil
}

func (s *SQLiteStore) GetWorkSession(ctx context.Context, id string) (*model.WorkSession, error) {
	return getWorkSession(ctx, s.db, id)
}

func (s *SQLiteStore) ListWorkSessions(ctx context.Context, filter storage.WorkSessionFilter) ([]model.WorkSession, error) {
	return listWorkSessions(ctx, s.db, filter)
}

// --- txStore methods (in-transaction) ---

func (t *txStore) BeginWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, error) {
	ws, err := beginWorkSession(ctx, t.dispatchQuery(), p)
	if err != nil {
		return nil, err
	}
	t.maybeExport("work_sessions", ws.ID, ws)
	return ws, nil
}

func (t *txStore) EndWorkSession(ctx context.Context, id string, p model.EndWorkSession) (*model.WorkSession, error) {
	ws, err := endWorkSession(ctx, t.dispatchQuery(), id, p)
	if err != nil {
		return nil, err
	}
	t.maybeExport("work_sessions", ws.ID, ws)
	return ws, nil
}

func (t *txStore) GetWorkSession(ctx context.Context, id string) (*model.WorkSession, error) {
	return getWorkSession(ctx, t.tx, id)
}

func (t *txStore) ListWorkSessions(ctx context.Context, filter storage.WorkSessionFilter) ([]model.WorkSession, error) {
	return listWorkSessions(ctx, t.tx, filter)
}
