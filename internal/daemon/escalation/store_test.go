package escalation

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(":memory:")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestEscalation_Create(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	esc := &Escalation{
		TaskID:       "task-1",
		Question:     "Which approach?",
		Options:      []string{"A", "B", "C"},
		Metadata:     map[string]string{"worktree_path": "/tmp/task-1"},
		ExecutorName: "agent-alpha",
	}

	created, err := s.CreateEscalation(ctx, esc)
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	if created.ID == "" {
		t.Fatal("expected non-empty ID")
	}
	if created.TaskID != "task-1" {
		t.Errorf("TaskID = %q, want %q", created.TaskID, "task-1")
	}
	if created.Question != "Which approach?" {
		t.Errorf("Question = %q, want %q", created.Question, "Which approach?")
	}
	if len(created.Options) != 3 || created.Options[0] != "A" {
		t.Errorf("Options = %v, want [A B C]", created.Options)
	}
	if created.Metadata["worktree_path"] != "/tmp/task-1" {
		t.Errorf("Metadata[worktree_path] = %q, want %q", created.Metadata["worktree_path"], "/tmp/task-1")
	}
	if created.CreatedAt.IsZero() {
		t.Error("expected non-zero CreatedAt")
	}
	if created.ResolvedAt != nil {
		t.Error("expected nil ResolvedAt for new escalation")
	}
	if created.Answer != "" {
		t.Errorf("Answer = %q, want empty", created.Answer)
	}
	if created.ExecutorName != "agent-alpha" {
		t.Errorf("ExecutorName = %q, want %q", created.ExecutorName, "agent-alpha")
	}
}

func TestEscalation_GetByID(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	created, err := s.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-2",
		Question:     "What next?",
		Options:      []string{"X", "Y"},
		Metadata:     map[string]string{"workflow_state": "waiting_for_human"},
		ExecutorName: "agent-beta",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	got, err := s.GetEscalation(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetEscalation: %v", err)
	}

	if got.ID != created.ID {
		t.Errorf("ID = %q, want %q", got.ID, created.ID)
	}
	if got.TaskID != "task-2" {
		t.Errorf("TaskID = %q, want %q", got.TaskID, "task-2")
	}
	if got.Question != "What next?" {
		t.Errorf("Question = %q, want %q", got.Question, "What next?")
	}
	if len(got.Options) != 2 || got.Options[1] != "Y" {
		t.Errorf("Options = %v, want [X Y]", got.Options)
	}
	if got.Metadata["workflow_state"] != "waiting_for_human" {
		t.Errorf("Metadata[workflow_state] = %q, want %q", got.Metadata["workflow_state"], "waiting_for_human")
	}
}

func TestEscalation_GetByID_NotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	_, err := s.GetEscalation(ctx, "nonexistent")
	if err == nil {
		t.Fatal("expected error for nonexistent ID")
	}
}

func TestEscalation_Resolve(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	created, err := s.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-3",
		Question:     "Pick one",
		Options:      []string{"1", "2"},
		ExecutorName: "agent-gamma",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	resolved, err := s.ResolveEscalation(ctx, created.ID, "2", "agent-resolver-7")
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}

	if resolved.Answer != "2" {
		t.Errorf("Answer = %q, want %q", resolved.Answer, "2")
	}
	if resolved.ResolvedBy != "agent-resolver-7" {
		t.Errorf("ResolvedBy = %q, want %q", resolved.ResolvedBy, "agent-resolver-7")
	}
	if resolved.ResolvedAt == nil {
		t.Fatal("expected non-nil ResolvedAt")
	}
	if time.Since(*resolved.ResolvedAt) > 5*time.Second {
		t.Errorf("ResolvedAt too far in the past: %v", resolved.ResolvedAt)
	}

	// resolved_by must be durable: a fresh read (the store is the source of
	// truth) must return the persisted resolver, not just the in-memory
	// return value from ResolveEscalation.
	reread, err := s.GetEscalation(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetEscalation after resolve: %v", err)
	}
	if reread.ResolvedBy != "agent-resolver-7" {
		t.Errorf("reread ResolvedBy = %q, want %q", reread.ResolvedBy, "agent-resolver-7")
	}
}

func TestEscalation_Resolve_NotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	_, err := s.ResolveEscalation(ctx, "nonexistent", "answer", "operator")
	if err == nil {
		t.Fatal("expected error for nonexistent ID")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("ResolveEscalation on missing id: err = %v, want ErrNotFound", err)
	}
}

// TestEscalation_Resolve_AtomicRoundTrip asserts that the record returned by the
// single-statement UPDATE ... RETURNING ResolveEscalation is the row actually
// persisted: every resolved field on the returned value matches a subsequent
// independent read, and the unmodified create-time fields are preserved
// verbatim. This is the round-trip guarantee for the atomic resolution path.
func TestEscalation_Resolve_AtomicRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	created, err := s.CreateEscalation(ctx, &Escalation{
		TaskID:         "task-atomic",
		Question:       "Which path?",
		Options:        []string{"left", "right"},
		Metadata:       map[string]string{"workflow_state": "waiting_for_human"},
		ExecutorName:   "agent-delta",
		ContextSummary: "blocked on a decision",
		WorktreePath:   "/tmp/task-atomic",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	resolved, err := s.ResolveEscalation(ctx, created.ID, "right", "agent-resolver-9")
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}

	// The returned record carries the resolution we just wrote.
	if resolved.Answer != "right" {
		t.Errorf("Answer = %q, want %q", resolved.Answer, "right")
	}
	if resolved.ResolvedBy != "agent-resolver-9" {
		t.Errorf("ResolvedBy = %q, want %q", resolved.ResolvedBy, "agent-resolver-9")
	}
	if resolved.ResolvedAt == nil {
		t.Fatal("expected non-nil ResolvedAt on returned record")
	}

	// The returned record also preserves the create-time fields untouched.
	if resolved.TaskID != created.TaskID {
		t.Errorf("TaskID = %q, want %q", resolved.TaskID, created.TaskID)
	}
	if resolved.Question != created.Question {
		t.Errorf("Question = %q, want %q", resolved.Question, created.Question)
	}
	if resolved.ExecutorName != created.ExecutorName {
		t.Errorf("ExecutorName = %q, want %q", resolved.ExecutorName, created.ExecutorName)
	}
	if resolved.ContextSummary != created.ContextSummary {
		t.Errorf("ContextSummary = %q, want %q", resolved.ContextSummary, created.ContextSummary)
	}
	if resolved.WorktreePath != created.WorktreePath {
		t.Errorf("WorktreePath = %q, want %q", resolved.WorktreePath, created.WorktreePath)
	}
	if len(resolved.Options) != 2 || resolved.Options[0] != "left" || resolved.Options[1] != "right" {
		t.Errorf("Options = %v, want [left right]", resolved.Options)
	}
	if resolved.Metadata["workflow_state"] != "waiting_for_human" {
		t.Errorf("Metadata[workflow_state] = %q, want %q", resolved.Metadata["workflow_state"], "waiting_for_human")
	}

	// An independent read returns exactly what the atomic op returned: the
	// RETURNING row is the row that was committed, not a separate later read.
	reread, err := s.GetEscalation(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetEscalation after resolve: %v", err)
	}
	if reread.Answer != resolved.Answer {
		t.Errorf("reread Answer = %q, want %q", reread.Answer, resolved.Answer)
	}
	if reread.ResolvedBy != resolved.ResolvedBy {
		t.Errorf("reread ResolvedBy = %q, want %q", reread.ResolvedBy, resolved.ResolvedBy)
	}
	if reread.ResolvedAt == nil || !reread.ResolvedAt.Equal(*resolved.ResolvedAt) {
		t.Errorf("reread ResolvedAt = %v, want %v", reread.ResolvedAt, resolved.ResolvedAt)
	}
}

func TestEscalation_ListPending(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// Create 3 escalations
	e1, _ := s.CreateEscalation(ctx, &Escalation{
		TaskID: "task-a", Question: "Q1", Options: []string{"a"}, ExecutorName: "x",
	})
	_, _ = s.CreateEscalation(ctx, &Escalation{
		TaskID: "task-b", Question: "Q2", Options: []string{"b"}, ExecutorName: "y",
	})
	_, _ = s.CreateEscalation(ctx, &Escalation{
		TaskID: "task-c", Question: "Q3", Options: []string{"c"}, ExecutorName: "z",
	})

	// Resolve one
	_, err := s.ResolveEscalation(ctx, e1.ID, "a", "operator")
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}

	// List pending — should exclude resolved
	pending, err := s.ListPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("ListPendingEscalations: %v", err)
	}

	if len(pending) != 2 {
		t.Fatalf("len(pending) = %d, want 2", len(pending))
	}

	// Verify resolved one is excluded
	for _, p := range pending {
		if p.ID == e1.ID {
			t.Errorf("resolved escalation %q should not appear in pending list", e1.ID)
		}
		if p.ResolvedAt != nil {
			t.Errorf("pending escalation %q has non-nil ResolvedAt", p.ID)
		}
	}
}

func TestEscalation_ListPending_Empty(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	pending, err := s.ListPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("ListPendingEscalations: %v", err)
	}
	if len(pending) != 0 {
		t.Errorf("len(pending) = %d, want 0", len(pending))
	}
}

func TestEscalation_Delete(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	created, err := s.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-delete",
		Question:     "Delete me?",
		Options:      []string{"yes"},
		ExecutorName: "agent-delete",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	if err := s.DeleteEscalation(ctx, created.ID); err != nil {
		t.Fatalf("DeleteEscalation: %v", err)
	}

	pending, err := s.ListPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("ListPendingEscalations: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending len = %d, want 0", len(pending))
	}
}

func TestEscalation_DeleteUnknownID(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.DeleteEscalation(ctx, "missing"); err != nil {
		t.Fatalf("DeleteEscalation missing: %v", err)
	}
}

func TestEscalation_CountPending(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	first, err := s.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-count-1",
		Question:     "Q1",
		Options:      []string{"a"},
		ExecutorName: "agent-1",
	})
	if err != nil {
		t.Fatalf("CreateEscalation(first): %v", err)
	}
	if _, err := s.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-count-2",
		Question:     "Q2",
		Options:      []string{"b"},
		ExecutorName: "agent-2",
	}); err != nil {
		t.Fatalf("CreateEscalation(second): %v", err)
	}

	count, err := s.CountPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("CountPendingEscalations(before resolve): %v", err)
	}
	if count != 2 {
		t.Fatalf("pending count before resolve = %d, want 2", count)
	}

	if _, err := s.ResolveEscalation(ctx, first.ID, "a", "operator"); err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}

	count, err = s.CountPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("CountPendingEscalations(after resolve): %v", err)
	}
	if count != 1 {
		t.Fatalf("pending count after resolve = %d, want 1", count)
	}
}

func TestImportTx_Commit_Persists(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	createdAt := time.Date(2026, time.June, 17, 10, 0, 0, 0, time.UTC)
	resolvedAt := createdAt.Add(5 * time.Minute)

	tx, err := s.BeginImportTx(ctx)
	if err != nil {
		t.Fatalf("BeginImportTx: %v", err)
	}
	first, err := tx.InsertEscalation(ctx, &Escalation{
		ID:             "import-esc-1",
		TaskID:         "task-import-1",
		Question:       "Which path?",
		Options:        []string{"A", "B"},
		Metadata:       map[string]string{"source": "interchange"},
		CreatedAt:      createdAt,
		ResolvedAt:     &resolvedAt,
		Answer:         "A",
		ResolvedBy:     "operator",
		ExecutorName:   "agent-import",
		ContextSummary: "preserve context",
		WorktreePath:   "/tmp/worktrees/import-1",
	})
	if err != nil {
		t.Fatalf("InsertEscalation(first): %v", err)
	}
	if _, err := tx.InsertEscalation(ctx, &Escalation{
		ID:        "import-esc-2",
		TaskID:    "task-import-2",
		Question:  "Proceed?",
		Options:   []string{"yes", "no"},
		CreatedAt: createdAt.Add(time.Minute),
	}); err != nil {
		t.Fatalf("InsertEscalation(second): %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	got, err := s.GetEscalation(ctx, first.ID)
	if err != nil {
		t.Fatalf("GetEscalation(first): %v", err)
	}
	if got.ID != first.ID || got.TaskID != first.TaskID || !got.CreatedAt.Equal(createdAt) {
		t.Fatalf("first = %#v, want ID/task/created_at preserved from %#v", got, first)
	}
	if got.ResolvedAt == nil || !got.ResolvedAt.Equal(resolvedAt) {
		t.Fatalf("ResolvedAt = %v, want %v", got.ResolvedAt, resolvedAt)
	}
	if got.Answer != "A" || got.ResolvedBy != "operator" || got.Metadata["source"] != "interchange" {
		t.Fatalf("first fidelity mismatch: %#v", got)
	}
	if _, err := s.GetEscalation(ctx, "import-esc-2"); err != nil {
		t.Fatalf("GetEscalation(second): %v", err)
	}
}

func TestImportTx_Rollback_Undoes(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	tx, err := s.BeginImportTx(ctx)
	if err != nil {
		t.Fatalf("BeginImportTx: %v", err)
	}
	if _, err := tx.InsertEscalation(ctx, &Escalation{
		ID:        "import-rollback",
		TaskID:    "task-import",
		Question:  "Rollback?",
		Options:   []string{"yes", "no"},
		CreatedAt: time.Date(2026, time.June, 17, 11, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("InsertEscalation: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}

	if _, err := s.GetEscalation(ctx, "import-rollback"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetEscalation error = %v, want ErrNotFound", err)
	}
	all, err := s.ListAllEscalations(ctx)
	if err != nil {
		t.Fatalf("ListAllEscalations: %v", err)
	}
	if len(all) != 0 {
		t.Fatalf("ListAllEscalations len = %d, want 0", len(all))
	}
}

func TestImportTx_Rollback_Idempotent(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	tx, err := s.BeginImportTx(ctx)
	if err != nil {
		t.Fatalf("BeginImportTx: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("first Rollback: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("second Rollback: %v", err)
	}

	tx, err = s.BeginImportTx(ctx)
	if err != nil {
		t.Fatalf("BeginImportTx(second): %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback after Commit: %v", err)
	}
}

func TestListEscalationsLimited_SQLLimit(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	first, err := s.CreateEscalation(ctx, &Escalation{
		TaskID: "task-limit-1", Question: "Q1", Options: []string{"a"}, ExecutorName: "x",
	})
	if err != nil {
		t.Fatalf("CreateEscalation(first): %v", err)
	}
	if _, err := s.CreateEscalation(ctx, &Escalation{
		TaskID: "task-limit-2", Question: "Q2", Options: []string{"b"}, ExecutorName: "y",
	}); err != nil {
		t.Fatalf("CreateEscalation(second): %v", err)
	}
	if _, err := s.CreateEscalation(ctx, &Escalation{
		TaskID: "task-limit-3", Question: "Q3", Options: []string{"c"}, ExecutorName: "z",
	}); err != nil {
		t.Fatalf("CreateEscalation(third): %v", err)
	}
	if _, err := s.ResolveEscalation(ctx, first.ID, "a", "operator"); err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}

	allLimited, err := s.ListAllEscalationsLimited(ctx, 2)
	if err != nil {
		t.Fatalf("ListAllEscalationsLimited: %v", err)
	}
	if len(allLimited) != 2 {
		t.Fatalf("ListAllEscalationsLimited len = %d, want 2", len(allLimited))
	}
	pendingLimited, err := s.ListPendingEscalationsLimited(ctx, 1)
	if err != nil {
		t.Fatalf("ListPendingEscalationsLimited: %v", err)
	}
	if len(pendingLimited) != 1 {
		t.Fatalf("ListPendingEscalationsLimited len = %d, want 1", len(pendingLimited))
	}
	all, err := s.ListAllEscalationsLimited(ctx, 0)
	if err != nil {
		t.Fatalf("ListAllEscalationsLimited unbounded: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("ListAllEscalationsLimited(0) len = %d, want 3", len(all))
	}
}

func TestEscalation_ContextSummaryAndWorktreePath(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	esc := &Escalation{
		TaskID:         "task-ctx",
		Question:       "Need guidance",
		Options:        []string{"A", "B"},
		Metadata:       map[string]string{"key": "val"},
		ExecutorName:   "agent-ctx",
		ContextSummary: "Agent was implementing feature X and hit a design ambiguity about the API contract.",
		WorktreePath:   "/tmp/worktrees/task-ctx",
	}

	created, err := s.CreateEscalation(ctx, esc)
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	if created.ContextSummary != esc.ContextSummary {
		t.Errorf("ContextSummary = %q, want %q", created.ContextSummary, esc.ContextSummary)
	}
	if created.WorktreePath != esc.WorktreePath {
		t.Errorf("WorktreePath = %q, want %q", created.WorktreePath, esc.WorktreePath)
	}

	// Round-trip through GetEscalation
	got, err := s.GetEscalation(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetEscalation: %v", err)
	}
	if got.ContextSummary != esc.ContextSummary {
		t.Errorf("GetEscalation ContextSummary = %q, want %q", got.ContextSummary, esc.ContextSummary)
	}
	if got.WorktreePath != esc.WorktreePath {
		t.Errorf("GetEscalation WorktreePath = %q, want %q", got.WorktreePath, esc.WorktreePath)
	}

	// Round-trip through ListPendingEscalations
	pending, err := s.ListPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("ListPendingEscalations: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending, got %d", len(pending))
	}
	if pending[0].ContextSummary != esc.ContextSummary {
		t.Errorf("ListPending ContextSummary = %q, want %q", pending[0].ContextSummary, esc.ContextSummary)
	}
	if pending[0].WorktreePath != esc.WorktreePath {
		t.Errorf("ListPending WorktreePath = %q, want %q", pending[0].WorktreePath, esc.WorktreePath)
	}
}

func TestEscalation_ContextSummaryAndWorktreePath_DefaultEmpty(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// Create without setting ContextSummary or WorktreePath — should default to empty.
	created, err := s.CreateEscalation(ctx, &Escalation{
		TaskID:   "task-noctx",
		Question: "Simple question",
		Options:  []string{"yes", "no"},
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	if created.ContextSummary != "" {
		t.Errorf("ContextSummary = %q, want empty", created.ContextSummary)
	}
	if created.WorktreePath != "" {
		t.Errorf("WorktreePath = %q, want empty", created.WorktreePath)
	}

	got, err := s.GetEscalation(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetEscalation: %v", err)
	}
	if got.ContextSummary != "" {
		t.Errorf("GetEscalation ContextSummary = %q, want empty", got.ContextSummary)
	}
	if got.WorktreePath != "" {
		t.Errorf("GetEscalation WorktreePath = %q, want empty", got.WorktreePath)
	}
}

// TestNewStore_UpgradesLegacyEscalationSchema proves NewStore migrates a
// pre-existing decision_inbox table that predates the migrated columns: the
// columns are added and an existing legacy row reads back through GetEscalation
// with default values.
func TestNewStore_UpgradesLegacyEscalationSchema(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "daemon.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := db.Exec(`
CREATE TABLE decision_inbox (
    id            TEXT PRIMARY KEY,
    task_id       TEXT NOT NULL,
    question      TEXT NOT NULL,
    options_json  TEXT NOT NULL DEFAULT '[]',
    created_at    TEXT NOT NULL,
    resolved_at   TEXT,
    answer        TEXT NOT NULL DEFAULT '',
    executor_name TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_decision_inbox_task ON decision_inbox(task_id);
CREATE INDEX IF NOT EXISTS idx_decision_inbox_pending ON decision_inbox(resolved_at) WHERE resolved_at IS NULL;
`); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	createdAt := time.Date(2026, time.June, 9, 12, 0, 0, 0, time.UTC)
	if _, err := db.Exec(
		`INSERT INTO decision_inbox (id, task_id, question, options_json, created_at, resolved_at, answer, executor_name)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"legacy-1", "legacy-task", "Legacy question?", `["yes","no"]`, createdAt.Format(time.RFC3339Nano), nil, "", "agent-legacy",
	); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	s, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	for _, column := range []string{"metadata_json", "context_summary", "worktree_path", "resolved_by"} {
		exists, err := escalationColumnExists(s.db, column)
		if err != nil {
			t.Fatalf("escalationColumnExists(%q): %v", column, err)
		}
		if !exists {
			t.Fatalf("expected column %q to exist after upgrade", column)
		}
	}

	got, err := s.GetEscalation(context.Background(), "legacy-1")
	if err != nil {
		t.Fatalf("GetEscalation legacy row: %v", err)
	}
	if got.TaskID != "legacy-task" {
		t.Errorf("TaskID = %q, want legacy-task", got.TaskID)
	}
	if len(got.Options) != 2 || got.Options[0] != "yes" || got.Options[1] != "no" {
		t.Errorf("Options = %v, want [yes no]", got.Options)
	}
	if len(got.Metadata) != 0 {
		t.Errorf("Metadata = %v, want empty map", got.Metadata)
	}
	if got.ContextSummary != "" {
		t.Errorf("ContextSummary = %q, want empty", got.ContextSummary)
	}
	if got.WorktreePath != "" {
		t.Errorf("WorktreePath = %q, want empty", got.WorktreePath)
	}
	if got.ResolvedBy != "" {
		t.Errorf("ResolvedBy = %q, want empty", got.ResolvedBy)
	}
}

// TestNewStore_RepeatedOpenIsIdempotent proves the PRAGMA-based column probe
// makes NewStore safe to call repeatedly on the same on-disk database: the
// second open must not re-add columns or error.
func TestNewStore_RepeatedOpenIsIdempotent(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "daemon.db")

	s1, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore first open: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close first store: %v", err)
	}

	s2, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore second open: %v", err)
	}
	if err := s2.Close(); err != nil {
		t.Fatalf("close second store: %v", err)
	}
}

// TestGenerateID_Sanity proves generateID yields non-empty, unique IDs across
// rapid successive calls (the previous UnixNano-based implementation could
// collide within the same nanosecond).
func TestGenerateID_Sanity(t *testing.T) {
	seen := make(map[string]struct{}, 100)
	for i := 0; i < 100; i++ {
		id := generateID()
		if id == "" {
			t.Fatalf("generateID returned empty ID at iteration %d", i)
		}
		if _, ok := seen[id]; ok {
			t.Fatalf("generateID returned duplicate ID %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestEscalation_OptionsRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// Test with empty options
	created, err := s.CreateEscalation(ctx, &Escalation{
		TaskID: "task-opt", Question: "Q?", Options: []string{}, ExecutorName: "e",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	got, err := s.GetEscalation(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetEscalation: %v", err)
	}
	if len(got.Options) != 0 {
		t.Errorf("Options = %v, want empty slice", got.Options)
	}
}

func TestEscalation_CreateNilReturnsTypedError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	created, err := s.CreateEscalation(ctx, nil)
	if !errors.Is(err, ErrEscalationRequired) {
		t.Fatalf("CreateEscalation(nil) error = %v, want ErrEscalationRequired", err)
	}
	if created != nil {
		t.Fatalf("CreateEscalation(nil) = %v, want nil escalation", created)
	}
}
