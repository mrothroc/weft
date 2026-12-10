package quest

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
)

// newTestStore opens a fresh file-backed quest.db in a temp dir. A file path
// (not :memory:) is used because WAL journal_mode is only meaningful for a
// file-backed DB, and because the acceptance criterion asks about a fresh
// quest.db on disk.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), ".weft", "quest.db")
	s, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// listTables returns the user tables in the store (excluding sqlite internal
// tables), sorted.
func listTables(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.Query(
		`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("listing tables: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating table names: %v", err)
	}
	sort.Strings(names)
	return names
}

// TestSchemaTablesExactly is the acceptance-criterion evidence: a fresh
// quest.db materializes EXACTLY the four quest tables and nothing else (no SDLC
// tables, no daemon tables).
func TestSchemaTablesExactly(t *testing.T) {
	s := newTestStore(t)
	got := listTables(t, s)
	want := []string{"_quest_meta", "quest_journal", "quests", "strands"}
	if len(got) != len(want) {
		t.Fatalf("table set mismatch:\n got=%v\nwant=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("table set mismatch:\n got=%v\nwant=%v", got, want)
		}
	}
}

func TestSchemaVersionStamped(t *testing.T) {
	s := newTestStore(t)
	var value string
	if err := s.db.QueryRow(
		`SELECT value FROM _quest_meta WHERE key='schema_version'`).Scan(&value); err != nil {
		t.Fatalf("reading schema_version: %v", err)
	}
	want := strconv.Itoa(SchemaVersion)
	if value != want {
		t.Fatalf("schema_version = %q, want %q", value, want)
	}
}

func TestQuestCRUD(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	q, err := s.CreateQuest(ctx, CreateQuest{Name: "focus A", Description: "desc"})
	if err != nil {
		t.Fatalf("CreateQuest: %v", err)
	}
	if q.ID == "" {
		t.Fatal("expected generated id")
	}
	if q.Workstream != "main" {
		t.Fatalf("workstream = %q, want default main", q.Workstream)
	}
	if q.Status != QuestStatusActive {
		t.Fatalf("status = %q, want active", q.Status)
	}
	if q.CreatedAt.IsZero() || q.UpdatedAt.IsZero() {
		t.Fatal("expected populated timestamps")
	}

	got, err := s.GetQuest(ctx, q.ID)
	if err != nil {
		t.Fatalf("GetQuest: %v", err)
	}
	if got.Name != "focus A" || got.Description != "desc" {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}

	// Optional parent + stack position.
	pos := 3
	child, err := s.CreateQuest(ctx, CreateQuest{
		Name:          "child",
		Workstream:    "side",
		ParentQuestID: q.ID,
		StackPosition: &pos,
		TokenBudget:   100,
	})
	if err != nil {
		t.Fatalf("CreateQuest child: %v", err)
	}
	gotChild, err := s.GetQuest(ctx, child.ID)
	if err != nil {
		t.Fatalf("GetQuest child: %v", err)
	}
	if gotChild.ParentQuestID == nil || *gotChild.ParentQuestID != q.ID {
		t.Fatalf("parent_quest_id not persisted: %+v", gotChild.ParentQuestID)
	}
	if gotChild.StackPosition == nil || *gotChild.StackPosition != 3 {
		t.Fatalf("stack_position not persisted: %+v", gotChild.StackPosition)
	}
	if gotChild.Workstream != "side" || gotChild.TokenBudget != 100 {
		t.Fatalf("child fields mismatch: %+v", gotChild)
	}

	all, err := s.ListQuests(ctx)
	if err != nil {
		t.Fatalf("ListQuests: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("ListQuests len = %d, want 2", len(all))
	}
	// Ordered by created_at ASC.
	if all[0].ID != q.ID {
		t.Fatalf("expected first quest to be the earliest, got %s", all[0].ID)
	}

	if _, err := s.GetQuest(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetQuest(missing) err = %v, want ErrNotFound", err)
	}
}

func TestStrandCRUD(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	q, err := s.CreateQuest(ctx, CreateQuest{Name: "q"})
	if err != nil {
		t.Fatalf("CreateQuest: %v", err)
	}

	st, err := s.CreateStrand(ctx, CreateStrand{QuestID: q.ID, Name: "s1"})
	if err != nil {
		t.Fatalf("CreateStrand: %v", err)
	}
	if st.Status != StrandStatusActive {
		t.Fatalf("strand status = %q, want active", st.Status)
	}

	// Child strand with a parent pointer.
	child, err := s.CreateStrand(ctx, CreateStrand{
		QuestID: q.ID, Name: "s2", ParentStrandID: st.ID,
	})
	if err != nil {
		t.Fatalf("CreateStrand child: %v", err)
	}
	gotChild, err := s.GetStrand(ctx, child.ID)
	if err != nil {
		t.Fatalf("GetStrand child: %v", err)
	}
	if gotChild.ParentStrandID == nil || *gotChild.ParentStrandID != st.ID {
		t.Fatalf("parent_strand_id not persisted: %+v", gotChild.ParentStrandID)
	}

	list, err := s.ListStrandsByQuest(ctx, q.ID)
	if err != nil {
		t.Fatalf("ListStrandsByQuest: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListStrandsByQuest len = %d, want 2", len(list))
	}

	if _, err := s.GetStrand(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetStrand(missing) err = %v, want ErrNotFound", err)
	}
}

func TestJournalAppendListNullableStrand(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	q, err := s.CreateQuest(ctx, CreateQuest{Name: "q"})
	if err != nil {
		t.Fatalf("CreateQuest: %v", err)
	}
	st, err := s.CreateStrand(ctx, CreateStrand{QuestID: q.ID, Name: "s"})
	if err != nil {
		t.Fatalf("CreateStrand: %v", err)
	}

	// Entry with no strand (NULL strand_id) and default payload.
	e1, err := s.AppendJournalEntry(ctx, CreateQuestJournalEntry{
		QuestID: q.ID, EventType: JournalEventQuestNew,
	})
	if err != nil {
		t.Fatalf("AppendJournalEntry e1: %v", err)
	}
	if e1.StrandID != "" {
		t.Fatalf("expected empty strand id, got %q", e1.StrandID)
	}
	if e1.PayloadJSON != "{}" {
		t.Fatalf("payload default = %q, want {}", e1.PayloadJSON)
	}

	// Entry attached to a strand with a real payload.
	e2, err := s.AppendJournalEntry(ctx, CreateQuestJournalEntry{
		QuestID: q.ID, StrandID: st.ID, EventType: JournalEventQuestSide,
		PayloadJSON: `{"k":"v"}`,
	})
	if err != nil {
		t.Fatalf("AppendJournalEntry e2: %v", err)
	}

	entries, err := s.ListJournalByQuest(ctx, q.ID)
	if err != nil {
		t.Fatalf("ListJournalByQuest: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("journal len = %d, want 2", len(entries))
	}
	if entries[0].StrandID != "" {
		t.Fatalf("entry[0] strand id = %q, want empty", entries[0].StrandID)
	}
	if entries[1].StrandID != st.ID {
		t.Fatalf("entry[1] strand id = %q, want %q", entries[1].StrandID, st.ID)
	}
	if entries[1].PayloadJSON != `{"k":"v"}` {
		t.Fatalf("entry[1] payload = %q", entries[1].PayloadJSON)
	}
	_ = e2
}

// TestForeignKeysEnforced proves PRAGMA foreign_keys=ON took effect: inserting
// a strand referencing a non-existent quest is rejected.
func TestForeignKeysEnforced(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if _, err := s.CreateStrand(ctx, CreateStrand{QuestID: "does-not-exist", Name: "s"}); err == nil {
		t.Fatal("expected FK violation for strand with unknown quest_id, got nil")
	}

	// Journal entry referencing a non-existent quest is likewise rejected.
	if _, err := s.AppendJournalEntry(ctx, CreateQuestJournalEntry{
		QuestID: "does-not-exist", EventType: JournalEventQuestNew,
	}); err == nil {
		t.Fatal("expected FK violation for journal entry with unknown quest_id, got nil")
	}
}

// TestCascadeDelete proves the ON DELETE CASCADE relationships materialized:
// deleting a quest removes its strands and journal entries.
func TestCascadeDelete(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	q, err := s.CreateQuest(ctx, CreateQuest{Name: "q"})
	if err != nil {
		t.Fatalf("CreateQuest: %v", err)
	}
	if _, err := s.CreateStrand(ctx, CreateStrand{QuestID: q.ID, Name: "s"}); err != nil {
		t.Fatalf("CreateStrand: %v", err)
	}
	if _, err := s.AppendJournalEntry(ctx, CreateQuestJournalEntry{
		QuestID: q.ID, EventType: JournalEventQuestNew,
	}); err != nil {
		t.Fatalf("AppendJournalEntry: %v", err)
	}

	if _, err := s.db.ExecContext(ctx, `DELETE FROM quests WHERE id = ?`, q.ID); err != nil {
		t.Fatalf("delete quest: %v", err)
	}

	strands, err := s.ListStrandsByQuest(ctx, q.ID)
	if err != nil {
		t.Fatalf("ListStrandsByQuest: %v", err)
	}
	if len(strands) != 0 {
		t.Fatalf("expected strands cascaded, got %d", len(strands))
	}
	entries, err := s.ListJournalByQuest(ctx, q.ID)
	if err != nil {
		t.Fatalf("ListJournalByQuest: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected journal cascaded, got %d", len(entries))
	}
}

// TestStatusCheckConstraint proves the CHECK constraint rejects out-of-enum
// status values (the store mirrors the SDLC schema's invariant).
func TestStatusCheckConstraint(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO quests (id, workstream, name, status, created_at, updated_at)
		 VALUES ('x', 'main', 'bad', 'not_a_status', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err == nil {
		t.Fatal("expected CHECK violation for invalid quest status, got nil")
	}

	q, err := s.CreateQuest(ctx, CreateQuest{Name: "q"})
	if err != nil {
		t.Fatalf("CreateQuest: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO strands (id, quest_id, name, status, created_at, updated_at)
		 VALUES ('y', ?, 'bad', 'not_a_status', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		q.ID,
	); err == nil {
		t.Fatal("expected CHECK violation for invalid strand status, got nil")
	}
}
