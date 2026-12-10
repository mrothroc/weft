package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSQLiteWorkSessionMetadataMerge(t *testing.T) {
	for _, transactional := range []bool{false, true} {
		t.Run(map[bool]string{false: "store", true: "transaction"}[transactional], func(t *testing.T) {
			s := newWorkSessionStoreForTest(t)
			ctx := t.Context()
			ws, err := s.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: "worker", TaskID: "task", RepoRoot: "/root", Metadata: map[string]string{"lineage": "keep"}})
			if err != nil {
				t.Fatal(err)
			}
			merge := func(m map[string]string) error {
				if transactional {
					return s.WithTx(ctx, func(tx storage.Store) error {
						return tx.(storage.WorkSessionMetadataMerger).MergeWorkSessionMetadata(ctx, ws.ID, m)
					})
				}
				return s.MergeWorkSessionMetadata(ctx, ws.ID, m)
			}
			if err := merge(map[string]string{"lease_execution_id": "run"}); err != nil {
				t.Fatal(err)
			}
			var raw string
			if err := s.db.QueryRowContext(ctx, "SELECT metadata_json FROM work_sessions WHERE id=?", ws.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var metadata map[string]string
			if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
				t.Fatal(err)
			}
			if metadata["lineage"] != "keep" || metadata["lease_execution_id"] != "run" {
				t.Fatalf("active metadata merge lost fields: %v", metadata)
			}
			if _, err := s.EndWorkSession(ctx, ws.ID, model.EndWorkSession{Status: model.WorkSessionStatusEnded}); err != nil {
				t.Fatal(err)
			}
			if err := merge(map[string]string{"lease_execution_id": "foreign"}); !errors.Is(err, model.ErrConflict) {
				t.Fatalf("terminal metadata merge accepted: %v", err)
			}
			ended, err := s.GetWorkSession(ctx, ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			if ended.Metadata["lease_execution_id"] != "run" {
				t.Fatal("terminal metadata changed")
			}
		})
	}
}

// Interleave a real competing write after the SELECT and before guarded UPDATE,
// rather than relying on wall-clock sleeps or goroutine scheduling.
type competingSessionQuerier struct {
	querier
	beforeUpdate func(context.Context) error
}

func (q competingSessionQuerier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(query, "UPDATE work_sessions SET metadata_json=") {
		if err := q.beforeUpdate(ctx); err != nil {
			return nil, err
		}
	}
	return q.querier.ExecContext(ctx, query, args...)
}
func TestSQLiteWorkSessionMetadataMergeRejectsStaleSnapshot(t *testing.T) {
	s := newWorkSessionStoreForTest(t)
	ctx := t.Context()
	ws, err := s.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: "worker", TaskID: "task", RepoRoot: "/root"})
	if err != nil {
		t.Fatal(err)
	}
	injected := false
	q := competingSessionQuerier{querier: s.db, beforeUpdate: func(ctx context.Context) error {
		injected = true
		_, err := s.db.ExecContext(ctx, "UPDATE work_sessions SET metadata_json=?,updated_at=? WHERE id=?", `{"winner":"preserved"}`, formatTime(ws.UpdatedAt.Add(time.Second)), ws.ID)
		return err
	}}
	err = mergeWorkSessionMetadata(ctx, q, ws.ID, map[string]string{"loser": "overwrite"})
	if !injected || !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale metadata merge accepted: interleaved=%v err=%v", injected, err)
	}
	got, err := s.GetWorkSession(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Metadata["winner"] != "preserved" || got.Metadata["loser"] != "" {
		t.Fatalf("stale metadata overwrote competing write: %v", got.Metadata)
	}
}
