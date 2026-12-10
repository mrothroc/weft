package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func newWorkSessionStoreForTest(t *testing.T) *SQLiteStore {
	t.Helper()
	dir := t.TempDir()
	store, err := New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestWorkSession_BeginAndGet(t *testing.T) {
	s := newWorkSessionStoreForTest(t)
	created, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{
		AgentID: "agent-a", TaskID: "task-1", RepoRoot: "/work/repo",
		BaselineGitSHA: "abc123", DirtyTreeHash: "deadbeef",
		ExecutionSource: "local", Metadata: map[string]string{"branch": "main"},
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	if created.ID == "" || created.Status != model.WorkSessionStatusActive || created.StartedAt.IsZero() {
		t.Fatalf("created session = %+v", created)
	}
	if created.EndedAt != nil || created.AgentID != "agent-a" || created.Metadata["branch"] != "main" {
		t.Errorf("created session fields = %+v", created)
	}
	if created.StartedAt.Location() != time.UTC {
		t.Errorf("StartedAt location = %v, want UTC", created.StartedAt.Location())
	}

	got, err := s.GetWorkSession(t.Context(), created.ID)
	if err != nil {
		t.Fatalf("GetWorkSession: %v", err)
	}
	if got.ID != created.ID || got.BaselineGitSHA != "abc123" {
		t.Errorf("GetWorkSession = %+v", got)
	}
}

func TestWorkSession_BeginValidation(t *testing.T) {
	s := newWorkSessionStoreForTest(t)
	cases := []model.BeginWorkSession{
		{AgentID: "agent-a", RepoRoot: "/work", ExecutionSource: "local"},
		{TaskID: "task-1", RepoRoot: "/work", ExecutionSource: "local"},
	}
	for i, input := range cases {
		if _, err := s.BeginWorkSession(t.Context(), input); !errors.Is(err, model.ErrInvalid) {
			t.Errorf("case %d: error = %v, want ErrInvalid", i, err)
		}
	}

	releaseOnly, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{
		AgentID: "agent-a", ReleaseID: "release-1", RepoRoot: "/work", ExecutionSource: "local",
	})
	if err != nil {
		t.Fatalf("release-only BeginWorkSession: %v", err)
	}
	if releaseOnly.ReleaseID != "release-1" || releaseOnly.TaskID != "" {
		t.Errorf("release-only session = %+v", releaseOnly)
	}
}

func TestWorkSession_EndLifecycle(t *testing.T) {
	s := newWorkSessionStoreForTest(t)
	sess, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{
		AgentID: "agent-a", TaskID: "task-1", RepoRoot: "/work", ExecutionSource: "local",
	})
	if err != nil {
		t.Fatalf("BeginWorkSession: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	ended, err := s.EndWorkSession(t.Context(), sess.ID, model.EndWorkSession{Status: model.WorkSessionStatusEnded})
	if err != nil {
		t.Fatalf("EndWorkSession: %v", err)
	}
	if ended.Status != model.WorkSessionStatusEnded || ended.EndedAt == nil || !ended.UpdatedAt.After(sess.UpdatedAt) {
		t.Errorf("ended session = %+v", ended)
	}
	if _, err := s.EndWorkSession(t.Context(), sess.ID, model.EndWorkSession{Status: model.WorkSessionStatusEnded}); !errors.Is(err, model.ErrConflict) {
		t.Errorf("second EndWorkSession error = %v, want ErrConflict", err)
	}
}

func TestWorkSession_EndValidationAndAbandon(t *testing.T) {
	s := newWorkSessionStoreForTest(t)
	for _, status := range []model.WorkSessionStatus{model.WorkSessionStatusActive, "garbage"} {
		sess, _ := s.BeginWorkSession(t.Context(), model.BeginWorkSession{
			AgentID: "agent-a", TaskID: "task-1", RepoRoot: "/work", ExecutionSource: "local",
		})
		if _, err := s.EndWorkSession(t.Context(), sess.ID, model.EndWorkSession{Status: status}); !errors.Is(err, model.ErrInvalid) {
			t.Errorf("EndWorkSession(%q) error = %v, want ErrInvalid", status, err)
		}
	}
	sess, _ := s.BeginWorkSession(t.Context(), model.BeginWorkSession{
		AgentID: "agent-a", TaskID: "task-2", RepoRoot: "/work", ExecutionSource: "local",
	})
	ended, err := s.EndWorkSession(t.Context(), sess.ID, model.EndWorkSession{Status: model.WorkSessionStatusAbandoned})
	if err != nil || ended.Status != model.WorkSessionStatusAbandoned {
		t.Fatalf("abandon result = %+v, error = %v", ended, err)
	}
}

func TestWorkSession_ListByFilter(t *testing.T) {
	s := newWorkSessionStoreForTest(t)
	ctx := context.Background()
	for _, input := range []model.BeginWorkSession{
		{AgentID: "agent-a", TaskID: "task-1", ReleaseID: "release-1", RepoRoot: "/work", ExecutionSource: "local"},
		{AgentID: "agent-a", TaskID: "task-2", ReleaseID: "release-1", RepoRoot: "/work", ExecutionSource: "local"},
		{AgentID: "agent-b", TaskID: "task-1", ReleaseID: "release-2", RepoRoot: "/other", ExecutionSource: "cloud"},
	} {
		if _, err := s.BeginWorkSession(ctx, input); err != nil {
			t.Fatalf("seed BeginWorkSession: %v", err)
		}
	}
	checks := []struct {
		filter storage.WorkSessionFilter
		want   int
	}{
		{storage.WorkSessionFilter{AgentID: "agent-a"}, 2},
		{storage.WorkSessionFilter{TaskID: "task-1"}, 2},
		{storage.WorkSessionFilter{ReleaseID: "release-2"}, 1},
		{storage.WorkSessionFilter{RepoRoot: "/work"}, 2},
		{storage.WorkSessionFilter{Limit: 2}, 2},
	}
	for _, check := range checks {
		got, err := s.ListWorkSessions(ctx, check.filter)
		if err != nil || len(got) != check.want {
			t.Errorf("ListWorkSessions(%+v) len=%d error=%v, want %d", check.filter, len(got), err, check.want)
		}
	}
}

func TestWorkSession_GetNotFound(t *testing.T) {
	s := newWorkSessionStoreForTest(t)
	if _, err := s.GetWorkSession(t.Context(), "missing"); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("GetWorkSession error = %v, want ErrNotFound", err)
	}
}
