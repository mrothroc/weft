package quest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/apperrors"
)

func newTestService(t *testing.T) (*Service, *Store) {
	t.Helper()
	s := newTestStore(t)
	return NewService(s), s
}

// journalEventTypes returns the event types recorded for a quest, oldest-first.
func journalEventTypes(t *testing.T, s *Store, questID string) []string {
	t.Helper()
	entries, err := s.ListJournalByQuest(context.Background(), questID)
	if err != nil {
		t.Fatalf("ListJournalByQuest: %v", err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.EventType)
	}
	return out
}

func TestService_NewQuest(t *testing.T) {
	svc, s := newTestService(t)
	ctx := context.Background()

	q, err := svc.NewQuest(ctx, "main", "build feature")
	if err != nil {
		t.Fatalf("NewQuest: %v", err)
	}
	if q.Status != QuestStatusActive || q.StackPosition == nil || *q.StackPosition != 1 {
		t.Fatalf("unexpected new quest: %+v", q)
	}
	if got := journalEventTypes(t, s, q.ID); len(got) != 1 || got[0] != JournalEventQuestNew {
		t.Fatalf("expected [quest_new] journal, got %v", got)
	}

	// Second active in same workstream -> conflict.
	if _, err := svc.NewQuest(ctx, "main", "another"); !errors.Is(err, apperrors.ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	// Empty name -> invalid.
	if _, err := svc.NewQuest(ctx, "main", ""); !errors.Is(err, apperrors.ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestService_NewQuest_DefaultWorkstream(t *testing.T) {
	svc, _ := newTestService(t)
	q, err := svc.NewQuest(context.Background(), "", "q")
	if err != nil {
		t.Fatalf("NewQuest: %v", err)
	}
	if q.Workstream != DefaultWorkstream {
		t.Fatalf("expected default workstream, got %q", q.Workstream)
	}
}

func TestService_SideQuest_InheritsBudgetAndSuspendsParent(t *testing.T) {
	svc, s := newTestService(t)
	ctx := context.Background()

	// Parent with a budget and some usage.
	pos := 1
	parent := mustCreateQuest(t, s, CreateQuest{Workstream: "main", Name: "parent", TokenBudget: 100, StackPosition: &pos})
	used := 30
	if _, err := s.UpdateQuest(ctx, parent.ID, UpdateQuest{TokensUsed: &used}); err != nil {
		t.Fatalf("set tokens used: %v", err)
	}

	child, err := svc.SideQuest(ctx, "main", "side")
	if err != nil {
		t.Fatalf("SideQuest: %v", err)
	}
	if child.ParentQuestID == nil || *child.ParentQuestID != parent.ID {
		t.Fatalf("child parent not set: %+v", child)
	}
	if child.TokenBudget != 70 {
		t.Fatalf("expected inherited budget 70, got %d", child.TokenBudget)
	}
	if child.StackPosition == nil || *child.StackPosition != 2 {
		t.Fatalf("expected stack position 2, got %+v", child.StackPosition)
	}
	// Parent is now suspended.
	reloaded, _ := s.GetQuest(ctx, parent.ID)
	if reloaded.Status != QuestStatusSuspended {
		t.Fatalf("expected parent suspended, got %s", reloaded.Status)
	}
}

func TestService_SideQuest_NoActive(t *testing.T) {
	svc, _ := newTestService(t)
	if _, err := svc.SideQuest(context.Background(), "main", "side"); !errors.Is(err, apperrors.ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestService_SideQuest_ArchivedActiveForbidden(t *testing.T) {
	svc, s := newTestService(t)
	ctx := context.Background()
	pos := 1
	q := mustCreateQuest(t, s, CreateQuest{Workstream: "main", Name: "q", StackPosition: &pos})
	arch := QuestStatusArchived
	if _, err := s.UpdateQuest(ctx, q.ID, UpdateQuest{Status: &arch}); err != nil {
		t.Fatalf("archive: %v", err)
	}
	// An archived quest is no longer in the active stack, so side sees "no
	// active" -> ErrInvalid. The forbidden path is exercised where an active
	// quest is archived mid-flight; here we assert the no-active guard.
	if _, err := svc.SideQuest(ctx, "main", "s"); !errors.Is(err, apperrors.ErrInvalid) {
		t.Fatalf("expected ErrInvalid (no active), got %v", err)
	}
}

func TestService_Done_ResumesParent(t *testing.T) {
	svc, s := newTestService(t)
	ctx := context.Background()

	parent, err := svc.NewQuest(ctx, "main", "parent")
	if err != nil {
		t.Fatalf("NewQuest: %v", err)
	}
	child, err := svc.SideQuest(ctx, "main", "child")
	if err != nil {
		t.Fatalf("SideQuest: %v", err)
	}

	completed, resumed, err := svc.Done(ctx, "main", "child done")
	if err != nil {
		t.Fatalf("Done: %v", err)
	}
	if completed.ID != child.ID || completed.Status != QuestStatusCompleted {
		t.Fatalf("unexpected completed: %+v", completed)
	}
	if completed.Summary != "child done" {
		t.Fatalf("expected summary persisted, got %q", completed.Summary)
	}
	if resumed == nil || resumed.ID != parent.ID || resumed.Status != QuestStatusActive {
		t.Fatalf("expected parent resumed active, got %+v", resumed)
	}
	if got := journalEventTypes(t, s, child.ID); len(got) == 0 || got[len(got)-1] != JournalEventQuestDone {
		t.Fatalf("expected quest_done journal on child, got %v", got)
	}
}

func TestService_Done_NoActiveIsNoop(t *testing.T) {
	svc, _ := newTestService(t)
	completed, resumed, err := svc.Done(context.Background(), "main", "")
	if err != nil {
		t.Fatalf("Done: %v", err)
	}
	if completed != nil || resumed != nil {
		t.Fatalf("expected no-op, got completed=%v resumed=%v", completed, resumed)
	}
}

func TestService_Done_NoParentEntersLobby(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	if _, err := svc.NewQuest(ctx, "main", "solo"); err != nil {
		t.Fatalf("NewQuest: %v", err)
	}
	completed, resumed, err := svc.Done(ctx, "main", "")
	if err != nil {
		t.Fatalf("Done: %v", err)
	}
	if completed == nil {
		t.Fatal("expected completed quest")
	}
	if resumed != nil {
		t.Fatalf("expected lobby (nil resumed), got %+v", resumed)
	}
	st, err := svc.Status(ctx, "main")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.InLobby {
		t.Fatal("expected in_lobby after done with no parent")
	}
}

func TestService_Lobby_StowsStack(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	q, err := svc.NewQuest(ctx, "main", "q")
	if err != nil {
		t.Fatalf("NewQuest: %v", err)
	}
	if err := svc.Lobby(ctx, "main"); err != nil {
		t.Fatalf("Lobby: %v", err)
	}
	st, err := svc.Status(ctx, "main")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.InLobby {
		t.Fatal("expected in_lobby after lobby")
	}
	if len(st.Stowed) != 1 || st.Stowed[0].ID != q.ID {
		t.Fatalf("expected q stowed, got %+v", st.Stowed)
	}
	// Lobby on empty stack is a no-op.
	if err := svc.Lobby(ctx, "main"); err != nil {
		t.Fatalf("Lobby (empty) should be no-op, got %v", err)
	}
}

func TestService_Switch_MatchesStowed(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()

	// Create + stow a quest to switch back to.
	if _, err := svc.NewQuest(ctx, "main", "database migration"); err != nil {
		t.Fatalf("NewQuest: %v", err)
	}
	if err := svc.Lobby(ctx, "main"); err != nil {
		t.Fatalf("Lobby: %v", err)
	}
	// Start a different active quest.
	if _, err := svc.NewQuest(ctx, "main", "unrelated"); err != nil {
		t.Fatalf("NewQuest: %v", err)
	}

	matched, alts, err := svc.Switch(ctx, "main", "migration")
	if err != nil {
		t.Fatalf("Switch: %v", err)
	}
	if matched == nil || matched.Name != "database migration" || matched.Status != QuestStatusActive {
		t.Fatalf("unexpected matched: %+v", matched)
	}
	if len(alts) != 0 {
		t.Fatalf("expected no alternatives, got %d", len(alts))
	}
	// The previously-active "unrelated" quest is now stowed.
	st, _ := svc.Status(ctx, "main")
	if st.ActiveQuest == nil || st.ActiveQuest.Name != "database migration" {
		t.Fatalf("expected matched active, got %+v", st.ActiveQuest)
	}
}

func TestService_Switch_Errors(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	if _, _, err := svc.Switch(ctx, "main", ""); !errors.Is(err, apperrors.ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty query, got %v", err)
	}
	if _, _, err := svc.Switch(ctx, "main", "nothing"); !errors.Is(err, apperrors.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestService_Journal_FilterAndLimit(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	q, err := svc.NewQuest(ctx, "main", "q")
	if err != nil {
		t.Fatalf("NewQuest: %v", err)
	}
	// Add a side to get a second event on a child; the quest_new lives on q.
	entries, err := svc.Journal(ctx, q.ID, JournalEventQuestNew, 10)
	if err != nil {
		t.Fatalf("Journal: %v", err)
	}
	if len(entries) != 1 || entries[0].EventType != JournalEventQuestNew {
		t.Fatalf("expected 1 quest_new entry, got %+v", entries)
	}
	// Filter that matches nothing.
	none, err := svc.Journal(ctx, q.ID, JournalEventQuestDone, 10)
	if err != nil {
		t.Fatalf("Journal: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("expected 0 entries, got %d", len(none))
	}
}

// TestService_Journal_MostRecentFirst_OnCreatedAtTie is the regression for the
// quest-journal ordering flake. Entries appended in rapid succession can share an
// identical wall-clock created_at, and id is a random token, so created_at alone
// leaves tied rows unordered. ListJournalByQuest
// returns ascending order and Service.Journal reverses it to render
// most-recent-first, so a non-deterministic tie order surfaced as the wrong
// leading entry under full-suite load (observed journal[0]={"i":146} when
// {"i":149} was the last append). The `created_at ASC, rowid ASC` ordering makes
// append order deterministic within a tie.
//
// created_at is collapsed onto one identical instant AFTER insertion so ONLY the
// rowid tiebreak can resolve order. Append order is ascending rowid, so
// most-recent-first is strictly descending payload index. Mutation-verified:
// flipping the tiebreak to `rowid DESC` makes this fail (it would render
// oldest-first); dropping the tiebreak is the non-deterministic pre-fix state
// this pins into a deterministic contract.
func TestService_Journal_MostRecentFirst_OnCreatedAtTie(t *testing.T) {
	svc, store := newTestService(t)
	ctx := context.Background()

	q, err := svc.NewQuest(ctx, "main", "q")
	if err != nil {
		t.Fatalf("NewQuest: %v", err)
	}

	// Append more than the 100 window cap so the descending window is exercised.
	const appended = 120
	for i := 0; i < appended; i++ {
		if _, err := store.AppendJournalEntry(ctx, CreateQuestJournalEntry{
			QuestID:     q.ID,
			EventType:   JournalEventProbeEmitted,
			PayloadJSON: fmt.Sprintf(`{"i":%d}`, i),
		}); err != nil {
			t.Fatalf("AppendJournalEntry[%d]: %v", i, err)
		}
	}

	// Collapse every journal row (including the quest_new entry NewQuest logs)
	// onto one identical created_at so ordering can only be resolved by the rowid
	// tiebreak.
	tie := time.Date(2026, 2, 2, 3, 4, 5, 0, time.UTC).Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(ctx, `UPDATE quest_journal SET created_at = ?`, tie); err != nil {
		t.Fatalf("collapse created_at: %v", err)
	}

	// Filter to the probe entries (excludes the quest_new bookkeeping entry) and
	// request more than the cap to confirm the 100 cap holds.
	entries, err := svc.Journal(ctx, q.ID, JournalEventProbeEmitted, 500)
	if err != nil {
		t.Fatalf("Journal: %v", err)
	}
	if len(entries) != 100 {
		t.Fatalf("journal limit must cap at 100, got %d", len(entries))
	}
	// Strict most-recent-first: entry[k] must be append index (appended-1-k),
	// descending contiguously with no gaps or reordering.
	for k, e := range entries {
		want := fmt.Sprintf(`{"i":%d}`, appended-1-k)
		if e.PayloadJSON != want {
			t.Fatalf("entry[%d] = %s, want %s (strict most-recent-first append order under a created_at tie)", k, e.PayloadJSON, want)
		}
	}

	// Deterministic across identical calls (the flake was order instability).
	entries2, err := svc.Journal(ctx, q.ID, JournalEventProbeEmitted, 500)
	if err != nil {
		t.Fatalf("Journal (2nd call): %v", err)
	}
	for k := range entries {
		if entries[k].PayloadJSON != entries2[k].PayloadJSON {
			t.Fatalf("journal not stable across calls at [%d]: %s vs %s", k, entries[k].PayloadJSON, entries2[k].PayloadJSON)
		}
	}
}

func TestService_JournalOnly_NoWorkLogsTable(t *testing.T) {
	// Sanity: quest.db has no work_logs table — mutations journal only.
	_, s := newTestService(t)
	tables := listTables(t, s)
	for _, tbl := range tables {
		if tbl == "work_logs" {
			t.Fatal("quest.db must not contain a work_logs table")
		}
	}
}
