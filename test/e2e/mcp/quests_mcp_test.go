package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_QuestFullLifecycle(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// 1. Create new quest.
	raw := s.CallTool("quest", map[string]any{
		"action": "new",
		"title":  "build auth system",
	})
	quest := e2eutil.ToolObject(t, raw)
	if quest["name"] != "build auth system" {
		t.Errorf("quest name = %v, want %q", quest["name"], "build auth system")
	}
	if quest["status"] != "active" {
		t.Errorf("quest status = %v, want %q", quest["status"], "active")
	}
	parentID := e2eutil.StringField(t, quest, "id")

	// 2. Verify status shows active quest.
	raw = s.CallTool("quest", map[string]any{
		"action": "status",
	})
	status := e2eutil.ToolObject(t, raw)
	if status["in_lobby"] == true {
		t.Error("should NOT be in lobby with active quest")
	}
	activeQuest, ok := status["active_quest"].(map[string]any)
	if !ok || activeQuest == nil {
		t.Fatal("active_quest should not be nil")
	}
	if activeQuest["name"] != "build auth system" {
		t.Errorf("active quest name = %v, want %q", activeQuest["name"], "build auth system")
	}

	// 3. Push a side quest.
	raw = s.CallTool("quest", map[string]any{
		"action": "side",
		"title":  "fix login bug",
	})
	sideQuest := e2eutil.ToolObject(t, raw)
	if sideQuest["name"] != "fix login bug" {
		t.Errorf("side quest name = %v, want %q", sideQuest["name"], "fix login bug")
	}
	if sideQuest["status"] != "active" {
		t.Errorf("side quest status = %v, want %q", sideQuest["status"], "active")
	}
	if sideQuest["parent_quest_id"] != parentID {
		t.Errorf("side quest parent_quest_id = %v, want %q", sideQuest["parent_quest_id"], parentID)
	}

	// 4. Verify status shows side quest active, parent suspended.
	raw = s.CallTool("quest", map[string]any{
		"action": "status",
	})
	status = e2eutil.ToolObject(t, raw)
	activeQuest, ok = status["active_quest"].(map[string]any)
	if !ok || activeQuest == nil {
		t.Fatalf("field %q is not an object (got %T) in response: %v", "active_quest", status["active_quest"], status)
	}
	if activeQuest["name"] != "fix login bug" {
		t.Errorf("active quest after side = %v, want %q", activeQuest["name"], "fix login bug")
	}
	// Stack should have 2 entries (active + suspended).
	stack, _ := status["stack"].([]any)
	if len(stack) != 2 {
		t.Errorf("stack should have 2 entries, got %d", len(stack))
	}

	// 5. Complete the side quest.
	raw = s.CallTool("quest", map[string]any{
		"action":  "done",
		"summary": "fixed the login bug",
	})
	doneResult := e2eutil.ToolObject(t, raw)
	archived, _ := doneResult["archived"].(map[string]any)
	if archived == nil || archived["name"] != "fix login bug" {
		t.Errorf("archived should be 'fix login bug', got: %v", archived)
	}
	resumed, _ := doneResult["resumed"].(map[string]any)
	if resumed == nil || resumed["name"] != "build auth system" {
		t.Errorf("resumed should be 'build auth system', got: %v", resumed)
	}

	// 6. Verify parent is now active again.
	raw = s.CallTool("quest", map[string]any{
		"action": "status",
	})
	status = e2eutil.ToolObject(t, raw)
	activeQuest, ok = status["active_quest"].(map[string]any)
	if !ok || activeQuest == nil {
		t.Fatalf("field %q is not an object (got %T) in response: %v", "active_quest", status["active_quest"], status)
	}
	if activeQuest["name"] != "build auth system" {
		t.Errorf("resumed active quest = %v, want %q", activeQuest["name"], "build auth system")
	}

	// 7. Complete the parent quest -- should enter lobby.
	// The proxy returns the raw handler payload {archived, resumed}; with no
	// parent to resume, resumed is null, which signals the lobby transition.
	raw = s.CallTool("quest", map[string]any{
		"action":  "done",
		"summary": "auth system complete",
	})
	doneResult = e2eutil.ToolObject(t, raw)
	if resumed, ok := doneResult["resumed"]; !ok || resumed != nil {
		t.Errorf("resumed should be nil after completing last quest, got: %v", resumed)
	}

	// 8. Verify lobby state.
	raw = s.CallTool("quest", map[string]any{
		"action": "status",
	})
	status = e2eutil.ToolObject(t, raw)
	if status["in_lobby"] != true {
		t.Error("should be in lobby")
	}
}

func TestMCP_QuestJournal(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create quest.
	raw := s.CallTool("quest", map[string]any{
		"action": "new",
		"title":  "journal test quest",
	})
	quest := e2eutil.ToolObject(t, raw)
	questID := e2eutil.StringField(t, quest, "id")

	// Push side quest.
	s.CallTool("quest", map[string]any{
		"action": "side",
		"title":  "journal side quest",
	})

	// Complete side quest.
	s.CallTool("quest", map[string]any{
		"action": "done",
	})

	// Enter lobby.
	s.CallTool("quest", map[string]any{
		"action": "lobby",
	})

	// Query journal for the original quest.
	raw = s.CallTool("quest", map[string]any{
		"action":   "journal",
		"quest_id": questID,
		"limit":    float64(50),
	})
	text := e2eutil.ToolText(t, raw)

	// The proxy returns the raw handler payload, which wraps journal entries
	// under a "data" key.
	var journalResult struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(text), &journalResult); err != nil {
		t.Fatalf("unmarshal journal: %v\npayload: %s", err, text)
	}
	entries := journalResult.Data

	// Should have at least quest_new event.
	if len(entries) == 0 {
		t.Fatal("expected at least 1 journal entry")
	}

	// Verify event types are present.
	eventTypes := make(map[string]bool)
	for _, e := range entries {
		if et, ok := e["event_type"].(string); ok {
			eventTypes[et] = true
		}
	}
	if !eventTypes["quest_new"] {
		t.Error("journal should contain quest_new event")
	}

	// Entries should be in chronological order (DESC by default in the storage layer).
	for i := 1; i < len(entries); i++ {
		prevTime, _ := entries[i-1]["created_at"].(string)
		curTime, _ := entries[i]["created_at"].(string)
		if curTime > prevTime {
			t.Errorf("entries not in DESC order: [%d]=%s > [%d]=%s", i, curTime, i-1, prevTime)
		}
	}
}

func TestMCP_QuestMultiWorkstream(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create quest in "frontend" workstream.
	raw := s.CallTool("quest", map[string]any{
		"action":     "new",
		"title":      "UI refactor",
		"workstream": "frontend",
	})
	feQuest := e2eutil.ToolObject(t, raw)
	if feQuest["workstream"] != "frontend" {
		t.Errorf("frontend quest workstream = %v, want %q", feQuest["workstream"], "frontend")
	}

	// Create quest in "backend" workstream (should succeed).
	raw = s.CallTool("quest", map[string]any{
		"action":     "new",
		"title":      "API endpoint",
		"workstream": "backend",
	})
	beQuest := e2eutil.ToolObject(t, raw)
	if beQuest["workstream"] != "backend" {
		t.Errorf("backend quest workstream = %v, want %q", beQuest["workstream"], "backend")
	}

	// Verify frontend workstream shows its own quest.
	raw = s.CallTool("quest", map[string]any{
		"action":     "status",
		"workstream": "frontend",
	})
	feStatus := e2eutil.ToolObject(t, raw)
	feActive, _ := feStatus["active_quest"].(map[string]any)
	if feActive == nil || feActive["name"] != "UI refactor" {
		t.Errorf("frontend active quest = %v, want UI refactor", feActive)
	}

	// Verify backend workstream shows its own quest.
	raw = s.CallTool("quest", map[string]any{
		"action":     "status",
		"workstream": "backend",
	})
	beStatus := e2eutil.ToolObject(t, raw)
	beActive, _ := beStatus["active_quest"].(map[string]any)
	if beActive == nil || beActive["name"] != "API endpoint" {
		t.Errorf("backend active quest = %v, want API endpoint", beActive)
	}

	// Attempt to create second quest in "frontend" should fail (conflict).
	raw = s.CallTool("quest", map[string]any{
		"action":     "new",
		"title":      "Another frontend quest",
		"workstream": "frontend",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("expected isError=true for duplicate quest in same workstream")
	}
	if len(result.Content) == 0 || !strings.Contains(strings.ToLower(result.Content[0].Text), "conflict") {
		t.Errorf("error should mention conflict, got: %+v", result.Content)
	}
}

func TestMCP_QuestLobby(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create quest and side quest.
	s.CallTool("quest", map[string]any{
		"action": "new",
		"title":  "lobby test quest",
	})
	s.CallTool("quest", map[string]any{
		"action": "side",
		"title":  "lobby side quest",
	})

	// Enter lobby.
	raw := s.CallTool("quest", map[string]any{
		"action": "lobby",
	})
	text := e2eutil.ToolText(t, raw)
	if !strings.Contains(strings.ToLower(text), "lobby") {
		t.Errorf("lobby response should mention lobby, got: %q", text)
	}

	// Verify lobby state.
	raw = s.CallTool("quest", map[string]any{
		"action": "status",
	})
	status := e2eutil.ToolObject(t, raw)
	if status["in_lobby"] != true {
		t.Error("should be in lobby")
	}
	stowed, _ := status["stowed"].([]any)
	if len(stowed) != 2 {
		t.Errorf("expected 2 stowed quests, got %d", len(stowed))
	}
}

func TestMCP_QuestSwitch(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create quest and stow via lobby.
	s.CallTool("quest", map[string]any{
		"action": "new",
		"title":  "database migration",
	})
	s.CallTool("quest", map[string]any{
		"action": "lobby",
	})

	// Create another quest (now active).
	s.CallTool("quest", map[string]any{
		"action": "new",
		"title":  "active quest",
	})

	// Switch to stowed quest by keyword.
	raw := s.CallTool("quest", map[string]any{
		"action": "switch",
		"query":  "database",
	})
	switchResult := e2eutil.ToolObject(t, raw)
	matched, _ := switchResult["matched"].(map[string]any)
	if matched == nil || matched["name"] != "database migration" {
		t.Errorf("matched should be 'database migration', got: %v", matched)
	}

	// Verify it's now active.
	raw = s.CallTool("quest", map[string]any{
		"action": "status",
	})
	status := e2eutil.ToolObject(t, raw)
	activeQuest, _ := status["active_quest"].(map[string]any)
	if activeQuest == nil || activeQuest["name"] != "database migration" {
		t.Errorf("active quest after switch = %v, want database migration", activeQuest)
	}
}

func TestMCP_QuestSideWithNoActive(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Side quest with no active quest should return error.
	raw := s.CallTool("quest", map[string]any{
		"action": "side",
		"title":  "orphan side quest",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("expected isError=true for side quest with no active quest")
	}
}

func TestMCP_QuestNewWithoutTitle(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// New quest without title should return error.
	raw := s.CallTool("quest", map[string]any{
		"action": "new",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("expected isError=true for quest without title")
	}
	if len(result.Content) == 0 || !strings.Contains(strings.ToLower(result.Content[0].Text), "title") {
		t.Errorf("error should mention title, got: %+v", result.Content)
	}
}

func TestMCP_QuestSwitchNotFound(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create and keep active quest so switch has something to stow.
	s.CallTool("quest", map[string]any{
		"action": "new",
		"title":  "active quest",
	})

	// Switch with no matching stowed quest should return error.
	raw := s.CallTool("quest", map[string]any{
		"action": "switch",
		"query":  "nonexistent",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("expected isError=true for no matching stowed quest")
	}
}

func TestMCP_QuestDoneInLobby(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Done in lobby is a graceful no-op (not an error). The proxy returns the
	// raw handler payload {archived, resumed}; both are null when there is no
	// active quest to complete and no parent to resume.
	raw := s.CallTool("quest", map[string]any{
		"action": "done",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if result.IsError {
		t.Fatalf("done in lobby should not be an error, got: %+v", result.Content)
	}
	doneResult := e2eutil.ToolObject(t, raw)
	archived, archivedPresent := doneResult["archived"]
	resumed, resumedPresent := doneResult["resumed"]
	if !archivedPresent || archived != nil {
		t.Errorf("archived should be nil in lobby, got: %v", archived)
	}
	if !resumedPresent || resumed != nil {
		t.Errorf("resumed should be nil in lobby, got: %v", resumed)
	}
}
