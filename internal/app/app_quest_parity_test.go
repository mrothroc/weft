package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/quest"
)

// TestCoreQuestParityMatrix is the single authoritative behavioral-parity
// artifact for the CORE quest provider (internal/quest, wired at
// app_quest_core.go as OwnerPlugin="core"). Under KB decision e8053dc0
// (Option 1) interactive quest is core-owned and served in-process identically
// in local and cloud mode; the cloud plugin is only a fire-and-forget activity
// sink. This suite asserts each row of the approved design's parity matrix
// (rows 1-17) against the core provider so the behavior a cloud session sees is
// provably the same one a local session sees.
//
// Row-to-subtest map (design matrix row -> subtest):
//
//	 1 status view shape            -> Row01_StatusViewShape
//	 2 in_lobby derivation          -> Row02_InLobbyDerivation
//	 3 new (start) + conflict       -> Row03_NewStartAndConflict
//	 4 side (LIFO push)             -> Row04_SideLifoPush
//	 5 token-budget inheritance     -> Row05_TokenBudgetInheritance
//	 6 done (LIFO pop) + resume     -> Row06_DoneLifoPopResumesParent
//	 7 done no-op                   -> Row07_DoneNoActiveIsNoop
//	 8 switch by substring          -> Row08_SwitchBySubstring
//	 9 switch not found             -> Row09_SwitchNotFound
//	10 lobby stow-all               -> Row10_LobbyStowsAll
//	11 journal order + limit cap    -> Row11_JournalOrderAndLimitCap
//	12 journaling on mutation       -> Row12_JournalingOnEveryMutation
//	13 interactive status set       -> Row13_InteractiveStatusSet
//	14 error mapping                -> Row14_ErrorMapping
//	15 decay is out-of-band         -> Row15_DecayNotAnInteractiveAction
//	16 activity mirror to sink      -> Row16_ActivityMirrorFiresToSink
//	17 workstream default           -> Row17_WorkstreamDefault
//
// Row 18 (tool ownership: OwnerPlugin=="core" wins the collision) is out of
// scope here — it is asserted by app_quest_manifest_ownership_test.go and the
// separate manifest-ownership task.
func TestCoreQuestParityMatrix(t *testing.T) {
	t.Run("Row01_StatusViewShape", func(t *testing.T) {
		h, ctx := newParityHandler(t)

		// Drive the status action through the core Handler and assert the WIRE
		// JSON shape (not just the Go struct) — a JSON-tag regression on
		// active_quest/stack/stowed/in_lobby would break local/cloud parity
		// through the handler/MCP surface, so the keys are the contract.
		empty := statusJSON(t, h, ctx, "main")
		if _, ok := empty["active_quest"]; ok {
			t.Fatalf("empty status must omit active_quest (omitempty), got %v", empty["active_quest"])
		}
		if arr, ok := empty["stack"].([]any); !ok || len(arr) != 0 {
			t.Fatalf("empty status stack must be an empty JSON array, got %#v", empty["stack"])
		}
		if arr, ok := empty["stowed"].([]any); !ok || len(arr) != 0 {
			t.Fatalf("empty status stowed must be an empty JSON array, got %#v", empty["stowed"])
		}
		if inLobby, ok := empty["in_lobby"].(bool); !ok || !inLobby {
			t.Fatalf("empty status in_lobby must be JSON true, got %#v", empty["in_lobby"])
		}

		// With an active quest the wire view exposes active_quest + a 1-element
		// stack whose ids match.
		q := newQuestViaHandler(t, h, ctx, "main", "build")
		st := statusJSON(t, h, ctx, "main")
		active, ok := st["active_quest"].(map[string]any)
		if !ok || active["id"] != q["id"] {
			t.Fatalf("active_quest must be the new quest on the wire, got %#v", st["active_quest"])
		}
		stack, ok := st["stack"].([]any)
		if !ok || len(stack) != 1 {
			t.Fatalf("stack must contain exactly the active quest, got %#v", st["stack"])
		}
		if first, ok := stack[0].(map[string]any); !ok || first["id"] != q["id"] {
			t.Fatalf("stack[0] id must match the active quest, got %#v", stack[0])
		}
	})

	t.Run("Row02_InLobbyDerivation", func(t *testing.T) {
		svc, _ := newParityService(t)
		ctx := context.Background()

		st, _ := svc.Status(ctx, "main")
		if !st.InLobby {
			t.Fatal("in_lobby must be true when there is no active quest")
		}
		if _, err := svc.NewQuest(ctx, "main", "q"); err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		st, _ = svc.Status(ctx, "main")
		if st.InLobby {
			t.Fatal("in_lobby must be false while a quest is active")
		}
	})

	t.Run("Row03_NewStartAndConflict", func(t *testing.T) {
		svc, _ := newParityService(t)
		ctx := context.Background()

		q, err := svc.NewQuest(ctx, "main", "first")
		if err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		if q.Status != quest.QuestStatusActive || q.StackPosition == nil || *q.StackPosition != 1 {
			t.Fatalf("new quest must be active at stack_position 1, got %+v", q)
		}
		// A second active quest in the same workstream conflicts.
		if _, err := svc.NewQuest(ctx, "main", "second"); !errors.Is(err, apperrors.ErrConflict) {
			t.Fatalf("second active in workstream must be ErrConflict, got %v", err)
		}
	})

	t.Run("Row04_SideLifoPush", func(t *testing.T) {
		svc, store := newParityService(t)
		ctx := context.Background()

		parent, err := svc.NewQuest(ctx, "main", "parent")
		if err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		child, err := svc.SideQuest(ctx, "main", "child")
		if err != nil {
			t.Fatalf("SideQuest: %v", err)
		}
		// The child is parented and pushed above the parent.
		if child.ParentQuestID == nil || *child.ParentQuestID != parent.ID {
			t.Fatalf("child.parent_quest_id must be the parent, got %+v", child.ParentQuestID)
		}
		if child.StackPosition == nil || *child.StackPosition != 2 {
			t.Fatalf("child must push to stack_position 2, got %+v", child.StackPosition)
		}
		// The parent is suspended (still on the stack, not active).
		reloaded, err := store.GetQuest(ctx, parent.ID)
		if err != nil {
			t.Fatalf("GetQuest: %v", err)
		}
		if reloaded.Status != quest.QuestStatusSuspended {
			t.Fatalf("parent must be suspended after a side push, got %s", reloaded.Status)
		}
		// side with no active quest is invalid.
		empty, _ := newParityService(t)
		if _, err := empty.SideQuest(ctx, "main", "x"); !errors.Is(err, apperrors.ErrInvalid) {
			t.Fatalf("side with no active quest must be ErrInvalid, got %v", err)
		}
	})

	t.Run("Row05_TokenBudgetInheritance", func(t *testing.T) {
		svc, store := newParityService(t)
		ctx := context.Background()

		// Parent with a budget of 100 and 30 used -> child inherits remaining 70.
		pos := 1
		parent, err := store.CreateQuest(ctx, quest.CreateQuest{
			Workstream: "main", Name: "parent", TokenBudget: 100, StackPosition: &pos,
		})
		if err != nil {
			t.Fatalf("CreateQuest: %v", err)
		}
		used := 30
		if _, err := store.UpdateQuest(ctx, parent.ID, quest.UpdateQuest{TokensUsed: &used}); err != nil {
			t.Fatalf("UpdateQuest: %v", err)
		}
		child, err := svc.SideQuest(ctx, "main", "child")
		if err != nil {
			t.Fatalf("SideQuest: %v", err)
		}
		if child.TokenBudget != 70 {
			t.Fatalf("child must inherit remaining budget 70 (100-30), got %d", child.TokenBudget)
		}
	})

	t.Run("Row06_DoneLifoPopResumesParent", func(t *testing.T) {
		svc, _ := newParityService(t)
		ctx := context.Background()

		parent, err := svc.NewQuest(ctx, "main", "parent")
		if err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		child, err := svc.SideQuest(ctx, "main", "child")
		if err != nil {
			t.Fatalf("SideQuest: %v", err)
		}
		completed, resumed, err := svc.Done(ctx, "main", "child wrapped")
		if err != nil {
			t.Fatalf("Done: %v", err)
		}
		if completed == nil || completed.ID != child.ID || completed.Status != quest.QuestStatusCompleted {
			t.Fatalf("done must complete the active child, got %+v", completed)
		}
		if completed.Summary != "child wrapped" {
			t.Fatalf("done must persist the summary, got %q", completed.Summary)
		}
		if resumed == nil || resumed.ID != parent.ID || resumed.Status != quest.QuestStatusActive {
			t.Fatalf("done must resume the suspended parent to active, got %+v", resumed)
		}
	})

	t.Run("Row07_DoneNoActiveIsNoop", func(t *testing.T) {
		svc, _ := newParityService(t)
		completed, resumed, err := svc.Done(context.Background(), "main", "")
		if err != nil {
			t.Fatalf("Done: %v", err)
		}
		if completed != nil || resumed != nil {
			t.Fatalf("done with no active quest must be a (nil,nil) no-op, got completed=%v resumed=%v", completed, resumed)
		}
	})

	t.Run("Row08_SwitchBySubstring", func(t *testing.T) {
		svc, _ := newParityService(t)
		ctx := context.Background()

		// Stow two quests whose names both contain "migration".
		mustSequence(t, svc, "main", "database migration", "schema migration plan")
		// Start an unrelated active quest, then switch back by substring.
		if _, err := svc.NewQuest(ctx, "main", "unrelated"); err != nil {
			t.Fatalf("NewQuest unrelated: %v", err)
		}
		matched, alternatives, err := svc.Switch(ctx, "main", "MIGRATION") // case-insensitive
		if err != nil {
			t.Fatalf("Switch: %v", err)
		}
		if matched == nil || matched.Status != quest.QuestStatusActive {
			t.Fatalf("switch must reactivate a matched quest, got %+v", matched)
		}
		// The matched quest and the single alternative must be the two DISTINCT
		// substring matches by identity — a duplicate or wrong alternative must
		// fail, so assert the exact name set rather than just the count.
		if len(alternatives) != 1 {
			t.Fatalf("switch must return the other substring match as an alternative, got %d", len(alternatives))
		}
		wantNames := map[string]bool{"database migration": true, "schema migration plan": true}
		if !wantNames[matched.Name] {
			t.Fatalf("matched name %q is not one of the two substring matches", matched.Name)
		}
		if !wantNames[alternatives[0].Name] {
			t.Fatalf("alternative name %q is not one of the two substring matches", alternatives[0].Name)
		}
		if matched.Name == alternatives[0].Name || matched.ID == alternatives[0].ID {
			t.Fatalf("matched and alternative must be distinct quests, both were %q/%s", matched.Name, matched.ID)
		}
		// The previously-active "unrelated" quest is stowed by the switch.
		st, _ := svc.Status(ctx, "main")
		if st.ActiveQuest == nil || st.ActiveQuest.ID != matched.ID {
			t.Fatalf("matched quest must be active after switch, got %+v", st.ActiveQuest)
		}
	})

	t.Run("Row09_SwitchNotFound", func(t *testing.T) {
		svc, _ := newParityService(t)
		ctx := context.Background()
		if _, _, err := svc.Switch(ctx, "main", "nothing-matches"); !errors.Is(err, apperrors.ErrNotFound) {
			t.Fatalf("switch with no stowed match must be ErrNotFound, got %v", err)
		}
	})

	t.Run("Row10_LobbyStowsAll", func(t *testing.T) {
		svc, _ := newParityService(t)
		ctx := context.Background()

		if _, err := svc.NewQuest(ctx, "main", "parent"); err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		if _, err := svc.SideQuest(ctx, "main", "child"); err != nil {
			t.Fatalf("SideQuest: %v", err)
		}
		if err := svc.Lobby(ctx, "main"); err != nil {
			t.Fatalf("Lobby: %v", err)
		}
		st, _ := svc.Status(ctx, "main")
		if !st.InLobby || st.ActiveQuest != nil {
			t.Fatalf("lobby must clear the active stack, got %+v", st)
		}
		if len(st.Stowed) != 2 {
			t.Fatalf("lobby must stow the entire active stack (2 quests), got %d", len(st.Stowed))
		}
		// lobby on an empty stack is a no-op.
		if err := svc.Lobby(ctx, "main"); err != nil {
			t.Fatalf("lobby on empty stack must be a no-op, got %v", err)
		}
	})

	t.Run("Row11_JournalOrderAndLimitCap", func(t *testing.T) {
		svc, store := newParityService(t)
		ctx := context.Background()

		q, err := svc.NewQuest(ctx, "main", "q")
		if err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		// Append entries carrying a monotonically increasing index in the payload
		// so ordering is actually observable (identical entries could not prove
		// most-recent-first). The last appended index is the highest.
		const appended = 150
		for i := 0; i < appended; i++ {
			if _, err := store.AppendJournalEntry(ctx, quest.CreateQuestJournalEntry{
				QuestID:     q.ID,
				EventType:   quest.JournalEventProbeEmitted,
				PayloadJSON: fmt.Sprintf(`{"i":%d}`, i),
			}); err != nil {
				t.Fatalf("AppendJournalEntry: %v", err)
			}
		}
		// limit is capped at 100 even when a larger limit is requested.
		entries, err := svc.Journal(ctx, q.ID, "", 500)
		if err != nil {
			t.Fatalf("Journal: %v", err)
		}
		if len(entries) != 100 {
			t.Fatalf("journal limit must cap at 100, got %d", len(entries))
		}
		// Most-recent-first: the leading entry must be the LAST one appended
		// (index appended-1), and the window must descend contiguously.
		if entries[0].EventType != quest.JournalEventProbeEmitted {
			t.Fatalf("journal must be most-recent-first, got leading %q", entries[0].EventType)
		}
		if got, want := entries[0].PayloadJSON, fmt.Sprintf(`{"i":%d}`, appended-1); got != want {
			t.Fatalf("journal[0] must be the most-recent append %s, got %s", want, got)
		}
		if got, want := entries[99].PayloadJSON, fmt.Sprintf(`{"i":%d}`, appended-100); got != want {
			t.Fatalf("journal must descend contiguously; entry[99] = %s, want %s", got, want)
		}
		// event_type filter narrows the result set.
		onlyNew, err := svc.Journal(ctx, q.ID, quest.JournalEventQuestNew, 100)
		if err != nil {
			t.Fatalf("Journal filter: %v", err)
		}
		if len(onlyNew) != 1 || onlyNew[0].EventType != quest.JournalEventQuestNew {
			t.Fatalf("event_type filter must return only quest_new, got %+v", onlyNew)
		}
	})

	t.Run("Row12_JournalingOnEveryMutation", func(t *testing.T) {
		svc, store := newParityService(t)
		ctx := context.Background()

		// new -> side each append their event to their own quest.
		parent, err := svc.NewQuest(ctx, "main", "parent")
		if err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		assertHasJournalEvent(t, store, parent.ID, quest.JournalEventQuestNew)

		child, err := svc.SideQuest(ctx, "main", "child")
		if err != nil {
			t.Fatalf("SideQuest: %v", err)
		}
		assertHasJournalEvent(t, store, child.ID, quest.JournalEventQuestSide)

		// done journals on the completed quest.
		if _, _, err := svc.Done(ctx, "main", ""); err != nil {
			t.Fatalf("Done: %v", err)
		}
		assertHasJournalEvent(t, store, child.ID, quest.JournalEventQuestDone)

		// lobby journals (anchored on the stowed active quest).
		if err := svc.Lobby(ctx, "main"); err != nil {
			t.Fatalf("Lobby: %v", err)
		}
		assertHasJournalEvent(t, store, parent.ID, quest.JournalEventQuestLobby)

		// switch journals on the reactivated quest.
		matched, _, err := svc.Switch(ctx, "main", "parent")
		if err != nil {
			t.Fatalf("Switch: %v", err)
		}
		assertHasJournalEvent(t, store, matched.ID, quest.JournalEventQuestSwitch)
	})

	t.Run("Row13_InteractiveStatusSet", func(t *testing.T) {
		svc, store := newParityService(t)
		ctx := context.Background()

		// A new/side/done/lobby sequence must produce exactly the interactive
		// status set: active, suspended, completed, stowed.
		parent, err := svc.NewQuest(ctx, "main", "parent") // active
		if err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		child, err := svc.SideQuest(ctx, "main", "child") // parent -> suspended
		if err != nil {
			t.Fatalf("SideQuest: %v", err)
		}
		if p, _ := store.GetQuest(ctx, parent.ID); p.Status != quest.QuestStatusSuspended {
			t.Fatalf("side must produce a suspended parent, got %s", p.Status)
		}
		if _, _, err := svc.Done(ctx, "main", ""); err != nil { // child -> completed, parent -> active
			t.Fatalf("Done: %v", err)
		}
		if c, _ := store.GetQuest(ctx, child.ID); c.Status != quest.QuestStatusCompleted {
			t.Fatalf("done must produce a completed quest, got %s", c.Status)
		}
		if err := svc.Lobby(ctx, "main"); err != nil { // parent -> stowed
			t.Fatalf("Lobby: %v", err)
		}
		if p, _ := store.GetQuest(ctx, parent.ID); p.Status != quest.QuestStatusStowed {
			t.Fatalf("lobby must produce a stowed quest, got %s", p.Status)
		}
	})

	t.Run("Row14_ErrorMapping", func(t *testing.T) {
		h, ctx := newParityHandler(t)

		// Each provider error class maps to its protocol code via the core
		// adapter questProtocolError (app_quest_core.go) — the same mapping
		// weft-local uses, so the wire error surface is identical.
		cases := []struct {
			name     string
			args     string
			wantCode string
		}{
			{"invalid_missing_action", `{}`, "INVALID_PARAMS"},
			{"invalid_unknown_action", `{"action":"teleport"}`, "INVALID_PARAMS"},
			{"not_found_switch", `{"action":"switch","query":"nope"}`, "NOT_FOUND"},
		}
		for _, tc := range cases {
			_, err := h.Handle(ctx, json.RawMessage(tc.args))
			if err == nil {
				t.Fatalf("%s: expected an error", tc.name)
			}
			if got := protocolCode(t, questProtocolError(err)); got != tc.wantCode {
				t.Fatalf("%s: mapped code = %q, want %q", tc.name, got, tc.wantCode)
			}
		}

		// Conflict: a second active quest in a workstream.
		if _, err := h.Handle(ctx, json.RawMessage(`{"action":"new","title":"a"}`)); err != nil {
			t.Fatalf("seed new: %v", err)
		}
		_, err := h.Handle(ctx, json.RawMessage(`{"action":"new","title":"b"}`))
		if got := protocolCode(t, questProtocolError(err)); got != "CONFLICT" {
			t.Fatalf("second active must map to CONFLICT, got %q", got)
		}

		// Sentinel coverage for the two classes the happy-path handler cannot
		// force here (forbidden + internal default), asserted directly against
		// the core mapping adapter.
		if got := protocolCode(t, questProtocolError(apperrors.ErrForbidden)); got != "FORBIDDEN" {
			t.Fatalf("ErrForbidden must map to FORBIDDEN, got %q", got)
		}
		if got := protocolCode(t, questProtocolError(errors.New("boom"))); got != "INTERNAL" {
			t.Fatalf("a non-sentinel error must map to INTERNAL, got %q", got)
		}
	})

	t.Run("Row15_DecayNotAnInteractiveAction", func(t *testing.T) {
		svc, store := newParityService(t)
		ctx := context.Background()

		// Drive the full interactive surface, then assert no quest ended up in a
		// decay status (cooling/archived) and no decay_* journal event was
		// appended by any interactive action — decay is an out-of-band sweep.
		parent, err := svc.NewQuest(ctx, "main", "parent")
		if err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		if _, err := svc.SideQuest(ctx, "main", "child"); err != nil {
			t.Fatalf("SideQuest: %v", err)
		}
		if _, _, err := svc.Done(ctx, "main", ""); err != nil {
			t.Fatalf("Done: %v", err)
		}
		if err := svc.Lobby(ctx, "main"); err != nil {
			t.Fatalf("Lobby: %v", err)
		}
		if _, _, err := svc.Switch(ctx, "main", "parent"); err != nil {
			t.Fatalf("Switch: %v", err)
		}

		all, err := store.ListQuestsFiltered(ctx, quest.QuestFilter{Workstream: "main"})
		if err != nil {
			t.Fatalf("ListQuestsFiltered: %v", err)
		}
		for _, q := range all {
			if q.Status == quest.QuestStatusCooling || q.Status == quest.QuestStatusArchived {
				t.Fatalf("interactive actions must never produce a decay status, got %s on %q", q.Status, q.ID)
			}
			for _, e := range journalEvents(t, store, q.ID) {
				if e == quest.JournalEventDecayCooling || e == quest.JournalEventDecayArchived {
					t.Fatalf("interactive actions must not emit decay journal events, got %q on %q", e, q.ID)
				}
			}
		}
		_ = parent
	})

	t.Run("Row16_ActivityMirrorFiresToSink", func(t *testing.T) {
		h, ctx := newParityHandler(t)

		// Wrap the REAL core quest tool (backed by the core handler) in the
		// activity-mirror decorator with a recording firer. This drives an actual
		// core mutation through the mirror — proving a successful mutation fires
		// one event to the quest:activity-sink so the dashboard feed survives in
		// cloud mode. (Existing mirror unit tests use hand-written result JSON;
		// this closes the gap by asserting against the core handler's own output.)
		firer := &parityRecordingFirer{}
		const strandID = "strand-parity"
		mirror := mcp.NewQuestMirrorTool(&coreHandlerTool{h: h, ctx: ctx}, firer, strandID)

		res, err := mirror.Handle(ctx, questReq(map[string]any{"action": "new", "title": "Ship the dashboard"}))
		if err != nil {
			t.Fatalf("mirror.Handle: %v", err)
		}
		if res == nil || res.IsError {
			t.Fatalf("mutation through the mirror must succeed, got %+v", res)
		}
		if len(firer.events) != 1 {
			t.Fatalf("a successful mutation must fire exactly one activity event, got %d", len(firer.events))
		}
		ev := firer.events[0]
		if ev.Action != "new" || ev.QuestID == "" || ev.QuestTitle != "Ship the dashboard" || ev.StrandID != strandID {
			t.Fatalf("mirrored event must carry the real core quest identity + strand, got %+v", ev)
		}

		// A read-only action (status) must NOT fire — the mirror only mirrors
		// mutations, so the sink is not spammed on every status poll.
		before := len(firer.events)
		if _, err := mirror.Handle(ctx, questReq(map[string]any{"action": "status"})); err != nil {
			t.Fatalf("mirror.Handle status: %v", err)
		}
		if len(firer.events) != before {
			t.Fatalf("a read-only status must not fire an activity event, fired %d extra", len(firer.events)-before)
		}
	})

	t.Run("Row17_WorkstreamDefault", func(t *testing.T) {
		svc, _ := newParityService(t)
		q, err := svc.NewQuest(context.Background(), "", "q") // empty workstream
		if err != nil {
			t.Fatalf("NewQuest: %v", err)
		}
		if q.Workstream != quest.DefaultWorkstream {
			t.Fatalf("empty workstream must default to %q, got %q", quest.DefaultWorkstream, q.Workstream)
		}
	})
}

// --- parity harness ---

// newParityService builds a fresh core quest Service over an isolated on-disk
// store (the same NewStore path the wired core provider uses at app_quest_core.go).
func newParityService(t *testing.T) (*quest.Service, *quest.Store) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), ".weft", "quest.db")
	store, err := quest.NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return quest.NewService(store), store
}

// newParityHandler builds the core quest Handler (the wire-shape dispatcher the
// wired ActiveBundleTool invokes) over a fresh store.
func newParityHandler(t *testing.T) (*quest.Handler, context.Context) {
	t.Helper()
	svc, _ := newParityService(t)
	return quest.NewHandler(svc), context.Background()
}

// statusJSON drives the status action through the core Handler and returns the
// decoded wire-shape JSON object, so tests can assert the JSON key contract
// (not just the Go struct) that local and cloud surfaces both depend on.
func statusJSON(t *testing.T, h *quest.Handler, ctx context.Context, workstream string) map[string]any {
	t.Helper()
	raw, err := h.Handle(ctx, json.RawMessage(fmt.Sprintf(`{"action":"status","workstream":%q}`, workstream)))
	if err != nil {
		t.Fatalf("status handle: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("status result is not a JSON object: %v (raw: %s)", err, raw)
	}
	return out
}

// newQuestViaHandler starts a quest through the core Handler and returns the
// decoded quest object from the wire result.
func newQuestViaHandler(t *testing.T, h *quest.Handler, ctx context.Context, workstream, title string) map[string]any {
	t.Helper()
	raw, err := h.Handle(ctx, json.RawMessage(fmt.Sprintf(`{"action":"new","workstream":%q,"title":%q}`, workstream, title)))
	if err != nil {
		t.Fatalf("new handle: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("new result is not a JSON object: %v (raw: %s)", err, raw)
	}
	return out
}

// mustSequence stows each named quest in turn (new then lobby) so they land in
// the stowed pool for switch-by-substring assertions.
func mustSequence(t *testing.T, svc *quest.Service, workstream string, names ...string) {
	t.Helper()
	ctx := context.Background()
	for _, name := range names {
		if _, err := svc.NewQuest(ctx, workstream, name); err != nil {
			t.Fatalf("NewQuest(%q): %v", name, err)
		}
		if err := svc.Lobby(ctx, workstream); err != nil {
			t.Fatalf("Lobby after %q: %v", name, err)
		}
	}
}

// journalEvents returns the journal event types recorded for a quest.
func journalEvents(t *testing.T, store *quest.Store, questID string) []string {
	t.Helper()
	entries, err := store.ListJournalByQuest(context.Background(), questID)
	if err != nil {
		t.Fatalf("ListJournalByQuest: %v", err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.EventType)
	}
	return out
}

// assertHasJournalEvent fails unless the quest's journal contains eventType.
func assertHasJournalEvent(t *testing.T, store *quest.Store, questID, eventType string) {
	t.Helper()
	for _, e := range journalEvents(t, store, questID) {
		if e == eventType {
			return
		}
	}
	t.Fatalf("quest %q journal must contain %q, got %v", questID, eventType, journalEvents(t, store, questID))
}

// protocolCode extracts the plugin.ProtocolError code from a mapped error.
func protocolCode(t *testing.T, err error) string {
	t.Helper()
	var pe *plugin.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected a *plugin.ProtocolError, got %T (%v)", err, err)
	}
	return pe.Code
}

// parityRecordingFirer captures mirrored activity events for assertion. Fire is
// synchronous so the test observes it deterministically.
type parityRecordingFirer struct {
	events []mcp.QuestEvent
}

func (r *parityRecordingFirer) Fire(e mcp.QuestEvent) { r.events = append(r.events, e) }

// coreHandlerTool adapts the core quest.Handler to the mcp.Tool interface the
// activity-mirror decorator wraps, returning the handler's result JSON as a
// single text-content block (the documented quest result contract the mirror
// parses). This is how the wired core provider is presented to the mirror.
type coreHandlerTool struct {
	h   *quest.Handler
	ctx context.Context
}

func (c *coreHandlerTool) Definition() gomcp.Tool { return gomcp.Tool{Name: "quest"} }

func (c *coreHandlerTool) Handle(_ context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	args, err := json.Marshal(req.Params.Arguments)
	if err != nil {
		return gomcp.NewToolResultError(err.Error()), nil
	}
	res, err := c.h.Handle(c.ctx, args)
	if err != nil {
		// A tool-level failure: surface as an error result (nil go-error) so the
		// mirror treats it as "do not fire", matching the real proxy contract.
		return gomcp.NewToolResultError(err.Error()), nil
	}
	return gomcp.NewToolResultText(string(res)), nil
}

// questReq builds a quest tool call request with the given arguments.
func questReq(args map[string]any) gomcp.CallToolRequest {
	var req gomcp.CallToolRequest
	req.Params.Name = "quest"
	req.Params.Arguments = args
	return req
}
