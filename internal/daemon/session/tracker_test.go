package session

import (
	"testing"
)

func TestTracker_StartAndGetSession(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-1", "claude")

	s := tr.GetSession("task-1")
	if s == nil {
		t.Fatal("expected session, got nil")
	}
	if s.TaskID != "task-1" {
		t.Errorf("TaskID = %q, want %q", s.TaskID, "task-1")
	}
	if s.ExecutorName != "claude" {
		t.Errorf("ExecutorName = %q, want %q", s.ExecutorName, "claude")
	}
	if s.Percentage != 0 {
		t.Errorf("Percentage = %d, want 0", s.Percentage)
	}
	// legacy StartSession leaves SessionID empty so earlier callers see no
	// behavior change.
	if s.SessionID != "" {
		t.Errorf("SessionID = %q, want empty for legacy StartSession", s.SessionID)
	}
}

func TestTracker_StartSessionWithID_StoresPersistentID(t *testing.T) {
	tr := NewTracker()
	tr.StartSessionWithID("task-1", "claude", "sess-abc")

	s := tr.GetSession("task-1")
	if s == nil {
		t.Fatal("expected session, got nil")
	}
	if s.SessionID != "sess-abc" {
		t.Errorf("SessionID = %q, want %q", s.SessionID, "sess-abc")
	}
	if s.TaskID != "task-1" || s.ExecutorName != "claude" {
		t.Errorf("base fields lost: %+v", s)
	}
}

func TestTracker_ActiveSessions_IncludesSessionID(t *testing.T) {
	tr := NewTracker()
	tr.StartSessionWithID("task-1", "claude", "sess-1")
	tr.StartSessionWithID("task-2", "codex", "sess-2")

	active := tr.ActiveSessions()
	if len(active) != 2 {
		t.Fatalf("len = %d, want 2", len(active))
	}
	idsByTask := map[string]string{}
	for _, s := range active {
		idsByTask[s.TaskID] = s.SessionID
	}
	if idsByTask["task-1"] != "sess-1" {
		t.Errorf("task-1 sess = %q, want sess-1", idsByTask["task-1"])
	}
	if idsByTask["task-2"] != "sess-2" {
		t.Errorf("task-2 sess = %q, want sess-2", idsByTask["task-2"])
	}
}

func TestTracker_GetSession_NotFound(t *testing.T) {
	tr := NewTracker()
	if s := tr.GetSession("nonexistent"); s != nil {
		t.Errorf("expected nil, got %+v", s)
	}
}

func TestTracker_UpdateProgress(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-1", "claude")

	ok := tr.UpdateProgress("task-1", 50, "halfway done")
	if !ok {
		t.Fatal("UpdateProgress returned false for existing session")
	}

	s := tr.GetSession("task-1")
	if s.Percentage != 50 {
		t.Errorf("Percentage = %d, want 50", s.Percentage)
	}
	if s.Notes != "halfway done" {
		t.Errorf("Notes = %q, want %q", s.Notes, "halfway done")
	}
}

func TestTracker_UpdateProgress_NotFound(t *testing.T) {
	tr := NewTracker()
	if ok := tr.UpdateProgress("nonexistent", 10, ""); ok {
		t.Error("UpdateProgress returned true for nonexistent session")
	}
}

func TestTracker_EndSession(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-1", "claude")

	ok := tr.EndSession("task-1")
	if !ok {
		t.Fatal("EndSession returned false for existing session")
	}
	if s := tr.GetSession("task-1"); s != nil {
		t.Error("session still exists after EndSession")
	}
}

func TestTracker_EndSession_NotFound(t *testing.T) {
	tr := NewTracker()
	if ok := tr.EndSession("nonexistent"); ok {
		t.Error("EndSession returned true for nonexistent session")
	}
}

func TestTracker_ActiveSessions(t *testing.T) {
	tr := NewTracker()
	tr.StartSession("task-1", "claude")
	tr.StartSession("task-2", "codex")

	sessions := tr.ActiveSessions()
	if len(sessions) != 2 {
		t.Fatalf("ActiveSessions = %d, want 2", len(sessions))
	}
}

func TestTracker_ActiveSessions_Empty(t *testing.T) {
	tr := NewTracker()
	sessions := tr.ActiveSessions()
	if len(sessions) != 0 {
		t.Fatalf("ActiveSessions = %d, want 0", len(sessions))
	}
}
