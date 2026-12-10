package cli_lifecycle

import (
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_QuestFullLifecycle(t *testing.T) {
	db := e2eutil.TestDB(t)

	// 1. Start a new quest.
	stdout, stderr, err := e2eutil.RunCLI(t, db, "quest", "new", "--title", "build auth system")
	if err != nil {
		t.Fatalf("quest new failed: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if !strings.Contains(stdout, "build auth system") {
		t.Errorf("new quest output should contain title, got: %q", stdout)
	}
	if !strings.Contains(stdout, "active") {
		t.Errorf("new quest should be active, got: %q", stdout)
	}

	// 2. Verify status shows active quest.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "status")
	if err != nil {
		t.Fatalf("quest status failed: %v", err)
	}
	if !strings.Contains(stdout, "build auth system") {
		t.Errorf("status should show active quest, got: %q", stdout)
	}
	// Proxy emits raw handler JSON; lobby state is the in_lobby field.
	if !strings.Contains(stdout, `"in_lobby":false`) {
		t.Errorf("should NOT be in lobby with active quest, got: %q", stdout)
	}

	// 3. Push a side quest.
	stdout, stderr, err = e2eutil.RunCLI(t, db, "quest", "side", "--title", "fix login bug")
	if err != nil {
		t.Fatalf("quest side failed: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if !strings.Contains(stdout, "fix login bug") {
		t.Errorf("side quest output should contain title, got: %q", stdout)
	}
	if !strings.Contains(stdout, "active") {
		t.Errorf("side quest should be active, got: %q", stdout)
	}

	// 4. Verify status shows side quest as active and parent as suspended.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "status")
	if err != nil {
		t.Fatalf("quest status after side: %v", err)
	}
	if !strings.Contains(stdout, "fix login bug") {
		t.Errorf("status should show side quest, got: %q", stdout)
	}

	// 5. Complete the side quest. Proxy emits raw handler JSON
	// {archived, resumed}; the side quest is archived and the parent resumed.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "done", "--summary", "fixed the login bug")
	if err != nil {
		t.Fatalf("quest done (side) failed: %v", err)
	}
	if !strings.Contains(stdout, `"archived"`) {
		t.Errorf("done output should include archived quest, got: %q", stdout)
	}
	if !strings.Contains(stdout, "fix login bug") {
		t.Errorf("done output should mention completed quest name, got: %q", stdout)
	}
	if !strings.Contains(stdout, `"resumed"`) {
		t.Errorf("done output should include resumed parent, got: %q", stdout)
	}
	if !strings.Contains(stdout, "build auth system") {
		t.Errorf("done output should mention resumed parent name, got: %q", stdout)
	}

	// 6. Verify parent is now active again.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "status")
	if err != nil {
		t.Fatalf("quest status after resume: %v", err)
	}
	if !strings.Contains(stdout, "build auth system") {
		t.Errorf("status should show parent quest active, got: %q", stdout)
	}

	// 7. Complete the parent quest -- should enter lobby. With no parent to
	// resume, the proxy payload reports resumed: null, signaling the lobby
	// transition.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "done", "--summary", "auth system complete")
	if err != nil {
		t.Fatalf("quest done (parent) failed: %v", err)
	}
	if !strings.Contains(stdout, `"archived"`) {
		t.Errorf("done output should include archived quest, got: %q", stdout)
	}
	if !strings.Contains(stdout, `"resumed":null`) {
		t.Errorf("done output should report resumed:null when entering lobby, got: %q", stdout)
	}

	// 8. Verify lobby state.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "status")
	if err != nil {
		t.Fatalf("quest status (lobby): %v", err)
	}
	if !strings.Contains(stdout, `"in_lobby":true`) {
		t.Errorf("status should show in_lobby:true, got: %q", stdout)
	}
}

func TestCLI_QuestJournal(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create quest and perform operations to generate journal entries.
	stdout := e2eutil.MustRunCLI(t, db, "quest", "new", "--title", "journal test quest")
	questID := e2eutil.ExtractID(t, stdout)

	// Side quest.
	_, _, err := e2eutil.RunCLI(t, db, "quest", "side", "--title", "journal side quest")
	if err != nil {
		t.Fatalf("quest side: %v", err)
	}

	// Done (complete side quest).
	_, _, err = e2eutil.RunCLI(t, db, "quest", "done")
	if err != nil {
		t.Fatalf("quest done: %v", err)
	}

	// Lobby.
	_, _, err = e2eutil.RunCLI(t, db, "quest", "lobby")
	if err != nil {
		t.Fatalf("quest lobby: %v", err)
	}

	// Query journal for the original quest.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "journal", "--quest-id", questID, "--limit", "50")
	if err != nil {
		t.Fatalf("quest journal: %v", err)
	}

	// Should contain at least quest_new event.
	if !strings.Contains(stdout, "quest_new") {
		t.Errorf("journal should contain quest_new event, got: %q", stdout)
	}
}

func TestCLI_QuestMultiWorkstream(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create quest in "frontend" workstream.
	stdout, _, err := e2eutil.RunCLI(t, db, "quest", "new", "--title", "UI refactor", "--workstream", "frontend")
	if err != nil {
		t.Fatalf("quest new (frontend): %v", err)
	}
	if !strings.Contains(stdout, "frontend") {
		t.Errorf("should show frontend workstream, got: %q", stdout)
	}

	// Create quest in "backend" workstream (different workstream, should succeed).
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "new", "--title", "API endpoint", "--workstream", "backend")
	if err != nil {
		t.Fatalf("quest new (backend): %v", err)
	}
	if !strings.Contains(stdout, "backend") {
		t.Errorf("should show backend workstream, got: %q", stdout)
	}

	// Verify each workstream shows its own quest.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "status", "--workstream", "frontend")
	if err != nil {
		t.Fatalf("quest status (frontend): %v", err)
	}
	if !strings.Contains(stdout, "UI refactor") {
		t.Errorf("frontend status should show UI refactor, got: %q", stdout)
	}

	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "status", "--workstream", "backend")
	if err != nil {
		t.Fatalf("quest status (backend): %v", err)
	}
	if !strings.Contains(stdout, "API endpoint") {
		t.Errorf("backend status should show API endpoint, got: %q", stdout)
	}

	// Attempt to create second quest in "frontend" should fail (ErrConflict).
	_, stderr, err := e2eutil.RunCLI(t, db, "quest", "new", "--title", "Another frontend quest", "--workstream", "frontend")
	if err == nil {
		t.Fatal("expected error for duplicate quest in same workstream")
	}
	combined := stderr + " "
	if !strings.Contains(strings.ToLower(combined), "conflict") {
		t.Errorf("error should mention conflict, got stderr: %q", stderr)
	}
}

func TestCLI_QuestLobby(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a quest.
	_, _, err := e2eutil.RunCLI(t, db, "quest", "new", "--title", "lobby test quest")
	if err != nil {
		t.Fatalf("quest new: %v", err)
	}

	// Push a side quest to create a stack.
	_, _, err = e2eutil.RunCLI(t, db, "quest", "side", "--title", "lobby side quest")
	if err != nil {
		t.Fatalf("quest side: %v", err)
	}

	// Enter lobby.
	stdout, _, err := e2eutil.RunCLI(t, db, "quest", "lobby")
	if err != nil {
		t.Fatalf("quest lobby: %v", err)
	}
	if !strings.Contains(strings.ToLower(stdout), "lobby") {
		t.Errorf("lobby output should mention lobby, got: %q", stdout)
	}

	// Verify lobby state.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "status")
	if err != nil {
		t.Fatalf("quest status: %v", err)
	}
	if !strings.Contains(stdout, `"in_lobby":true`) {
		t.Errorf("status should show in_lobby:true, got: %q", stdout)
	}
}

func TestCLI_QuestSwitch(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a quest and stow it via lobby.
	_, _, err := e2eutil.RunCLI(t, db, "quest", "new", "--title", "database migration")
	if err != nil {
		t.Fatalf("quest new: %v", err)
	}
	_, _, err = e2eutil.RunCLI(t, db, "quest", "lobby")
	if err != nil {
		t.Fatalf("quest lobby: %v", err)
	}

	// Create another quest (now active).
	_, _, err = e2eutil.RunCLI(t, db, "quest", "new", "--title", "active quest")
	if err != nil {
		t.Fatalf("quest new (active): %v", err)
	}

	// Switch to the stowed quest by keyword. The proxy binds positional args
	// only to the canonical id property, so the search keyword is passed via
	// the --query flag.
	stdout, _, err := e2eutil.RunCLI(t, db, "quest", "switch", "--query", "database")
	if err != nil {
		t.Fatalf("quest switch: %v", err)
	}
	if !strings.Contains(stdout, "database migration") {
		t.Errorf("switch output should mention matched quest, got: %q", stdout)
	}

	// Verify the switched quest is now active.
	stdout, _, err = e2eutil.RunCLI(t, db, "quest", "status")
	if err != nil {
		t.Fatalf("quest status after switch: %v", err)
	}
	if !strings.Contains(stdout, "database migration") {
		t.Errorf("status should show switched quest as active, got: %q", stdout)
	}
}

func TestCLI_QuestSideWithNoActive(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Side quest with no active quest should fail.
	_, stderr, err := e2eutil.RunCLI(t, db, "quest", "side", "--title", "orphan side quest")
	if err == nil {
		t.Fatal("expected error for side quest with no active quest")
	}
	if !strings.Contains(strings.ToLower(stderr), "invalid") {
		t.Errorf("error should mention invalid, got stderr: %q", stderr)
	}
}

func TestCLI_QuestDoneInLobby(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Done with no active quest is a graceful no-op (not an error). The proxy
	// emits the raw handler payload {archived, resumed}; both are null when
	// there is nothing to complete and no parent to resume.
	stdout, _, err := e2eutil.RunCLI(t, db, "quest", "done")
	if err != nil {
		t.Fatalf("quest done (lobby) should not error: %v", err)
	}
	if !strings.Contains(stdout, `"archived":null`) {
		t.Errorf("done in lobby should report archived:null, got: %q", stdout)
	}
	if !strings.Contains(stdout, `"resumed":null`) {
		t.Errorf("done in lobby should report resumed:null, got: %q", stdout)
	}
}
