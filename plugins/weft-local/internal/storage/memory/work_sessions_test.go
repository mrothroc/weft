package memory

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestMemoryWorkSession_WithClock_DeterministicTimestamps(t *testing.T) {
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	current := base
	s := NewWorkSessionStore(WithClock(func() time.Time { return current }))
	sess, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{
		AgentID: "agent-a", TaskID: "task-1", RepoRoot: "/work", ExecutionSource: "local",
	})
	if err != nil || !sess.StartedAt.Equal(base) {
		t.Fatalf("BeginWorkSession = %+v, error = %v", sess, err)
	}
	current = base.Add(10 * time.Second)
	ended, err := s.EndWorkSession(t.Context(), sess.ID, model.EndWorkSession{Status: model.WorkSessionStatusEnded})
	if err != nil || ended.EndedAt == nil || !ended.EndedAt.Equal(current) {
		t.Fatalf("EndWorkSession = %+v, error = %v", ended, err)
	}
}

func TestMemoryWorkSession_BeginGetAndCopy(t *testing.T) {
	s := NewWorkSessionStore()
	created, err := s.BeginWorkSession(t.Context(), model.BeginWorkSession{
		AgentID: "agent-a", TaskID: "task-1", RepoRoot: "/work",
		BaselineGitSHA: "abc", ExecutionSource: "local", Metadata: map[string]string{"key": "value"},
	})
	if err != nil || created.Status != model.WorkSessionStatusActive || created.StartedAt.IsZero() {
		t.Fatalf("BeginWorkSession = %+v, error = %v", created, err)
	}
	got, err := s.GetWorkSession(t.Context(), created.ID)
	if err != nil {
		t.Fatalf("GetWorkSession: %v", err)
	}
	got.Metadata["key"] = "changed"
	again, _ := s.GetWorkSession(t.Context(), created.ID)
	if again.Metadata["key"] != "value" {
		t.Errorf("returned copy mutated store: %+v", again.Metadata)
	}
}

func TestMemoryWorkSession_ValidationAndMissing(t *testing.T) {
	s := NewWorkSessionStore()
	for i, input := range []model.BeginWorkSession{
		{TaskID: "task-1", RepoRoot: "/work", ExecutionSource: "local"},
		{AgentID: "agent-a", RepoRoot: "/work", ExecutionSource: "local"},
	} {
		if _, err := s.BeginWorkSession(t.Context(), input); !errors.Is(err, model.ErrInvalid) {
			t.Errorf("case %d: error = %v, want ErrInvalid", i, err)
		}
	}
	if _, err := s.GetWorkSession(t.Context(), "missing"); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("GetWorkSession error = %v, want ErrNotFound", err)
	}
	if _, err := s.EndWorkSession(t.Context(), "missing", model.EndWorkSession{Status: model.WorkSessionStatusEnded}); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("EndWorkSession error = %v, want ErrNotFound", err)
	}
}

func TestMemoryWorkSession_EndLifecycle(t *testing.T) {
	s := NewWorkSessionStore()
	sess, _ := s.BeginWorkSession(t.Context(), model.BeginWorkSession{
		AgentID: "agent-a", TaskID: "task-1", RepoRoot: "/work", ExecutionSource: "local",
	})
	for _, status := range []model.WorkSessionStatus{model.WorkSessionStatusActive, "garbage"} {
		if _, err := s.EndWorkSession(t.Context(), sess.ID, model.EndWorkSession{Status: status}); !errors.Is(err, model.ErrInvalid) {
			t.Errorf("EndWorkSession(%q) error = %v, want ErrInvalid", status, err)
		}
	}
	ended, err := s.EndWorkSession(t.Context(), sess.ID, model.EndWorkSession{Status: model.WorkSessionStatusEnded})
	if err != nil || ended.EndedAt == nil {
		t.Fatalf("EndWorkSession = %+v, error = %v", ended, err)
	}
	if _, err := s.EndWorkSession(t.Context(), sess.ID, model.EndWorkSession{Status: model.WorkSessionStatusEnded}); !errors.Is(err, model.ErrConflict) {
		t.Errorf("second EndWorkSession error = %v, want ErrConflict", err)
	}
}

func TestMemoryWorkSession_ListFiltersAndFIFO(t *testing.T) {
	s := NewWorkSessionStore()
	ctx := context.Background()
	for _, input := range []model.BeginWorkSession{
		{AgentID: "agent-a", TaskID: "task-1", ReleaseID: "release-1", RepoRoot: "/work", ExecutionSource: "local"},
		{AgentID: "agent-a", TaskID: "task-2", ReleaseID: "release-1", RepoRoot: "/work", ExecutionSource: "local"},
		{AgentID: "agent-b", TaskID: "task-1", ReleaseID: "release-2", RepoRoot: "/other", ExecutionSource: "cloud"},
	} {
		if _, err := s.BeginWorkSession(ctx, input); err != nil {
			t.Fatalf("seed: %v", err)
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
		{storage.WorkSessionFilter{Limit: 1}, 1},
		{storage.WorkSessionFilter{Offset: 1}, 2},
	}
	for _, check := range checks {
		got, _ := s.ListWorkSessions(ctx, check.filter)
		if len(got) != check.want {
			t.Errorf("ListWorkSessions(%+v) len=%d, want %d", check.filter, len(got), check.want)
		}
	}

	for i := 3; i < maxWorkSessions+1; i++ {
		if _, err := s.BeginWorkSession(ctx, model.BeginWorkSession{
			AgentID: fmt.Sprintf("agent-%d", i), TaskID: "task", RepoRoot: "/work", ExecutionSource: "local",
		}); err != nil {
			t.Fatalf("FIFO seed %d: %v", i, err)
		}
	}
	all, _ := s.ListWorkSessions(ctx, storage.WorkSessionFilter{Limit: maxWorkSessions + 1})
	if len(all) != maxWorkSessions {
		t.Errorf("FIFO size = %d, want %d", len(all), maxWorkSessions)
	}
}
