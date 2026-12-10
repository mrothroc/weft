package runtime

import (
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// authorshipDesignContent includes all required sections and nested structural
// tags so structural review can pass before independent attestation.
const authorshipDesignContent = `<problem_analysis>The widget must be built. Constraint: it must stay small. Assumption: the store is available. Requirement: a narrow public interface.</problem_analysis>
<proposed_solution>Build the widget behind a narrow interface. <alternatives_considered>Buy a third-party widget, rejected on cost and on dependency weight.</alternatives_considered></proposed_solution>
<technical_decisions>Use the standard library only. Trade-off: fewer features in exchange for zero dependencies.</technical_decisions>
<implementation_plan><phases>Phase 1 define the interface. Phase 2 implement it. Phase 3 add tests.</phases> Deliverable: a working widget.</implementation_plan>
<testing_strategy>Unit tests per interface method, plus one integration test that drives the widget end to end.</testing_strategy>
<risk_assessment>Risk: scope creep past the narrow interface. Mitigation: the interface is fixed before implementation starts.</risk_assessment>`

// TestE2EDesignAuthorshipContinuity pins ADR 0001 decisions 1 and 3 — the two
// that ship enabled — against the bundled software-engineering process, where
// needs_design IS claimable because claiming it is how an executor is handed
// the job of WRITING the design.
//
// Decision 3 (authorship is recorded): the design records the storing agent.
// Decision 1 (claim continuity, the subtractive fix): the author's claim
// SURVIVES the design path. Before #1068, DesignService.autoTransitionTask
// cleared the claim when the design was stored, leaving the task at
// ready_for_implementation owned by nobody — the exact seam a fresh agent walks
// through to implement a design it never wrote.
func TestE2EDesignAuthorshipContinuity(t *testing.T) {
	tmpDir := t.TempDir()
	s := e2eutil.StartMCPWithEnv(t, tmpDir+"/test.db", tmpDir)

	const author = "e2e-authorship-agent-A"

	projectID := e2eutil.StringField(t, e2eutil.ToolObject(t, s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Authorship Continuity Project",
	})), "id")

	task := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":       "create",
		"project_id":   projectID,
		"name":         "Design-authored task",
		"needs_design": true,
	}))
	taskID := e2eutil.StringField(t, task, "id")
	if task["status"] != "needs_design" {
		t.Fatalf("initial status = %v, want needs_design", task["status"])
	}

	// The author claims the design stage, exactly as a dispatched design
	// executor would.
	claimed := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": author,
	}))
	if claimed["status"] != "claimed" {
		t.Fatalf("status after design claim = %v, want claimed", claimed["status"])
	}

	// Storing the design auto-transitions the task. No agent_id is passed:
	// authorship must resolve from the CURRENT CLAIMANT, which is the path a
	// real design executor takes.
	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "store", "task_id": taskID}, authorshipDesignContent))

	// Structural review preserves design_ready and requires independent approval.
	review := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "review", "task_id": taskID}))
	if v, ok := review["status_transition"]; !ok || v != nil {
		t.Fatalf("review transition must be explicit null: %#v", review)
	}

	design := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{
		"action":  "get_by_task",
		"task_id": taskID,
	}))
	if got := design["status"]; got != "draft" {
		t.Fatalf("design status = %v, want draft after structural review", got)
	}
	// ADR 0001 decision 3. An empty author is not merely a missing field: it is
	// the UNDETERMINED population, which the contract ALLOWS. A regression here
	// would therefore not refuse anything — it would silently admit every claim.
	if got := design["author"]; got != author {
		t.Errorf("design author = %v, want %q — authorship was not recorded, so every claim on this task is UNDETERMINED and allowed", got, author)
	}

	// ADR 0001 decision 1. The author's claim must survive the system-driven
	// transitions the design path performs.
	after := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "get", "id": taskID}))
	if after["status"] != "design_ready" {
		t.Fatalf("task status after structural review = %v, want design_ready", after["status"])
	}
	if got := after["claimed_by"]; got != author {
		t.Errorf("claimed_by after the design path = %v, want %q — the author's claim was dropped, which is the handoff seam ADR 0001 closes", got, author)
	}
	attestE2EDesign(t, s, taskID, review)
	// Read the claim back before anything re-claims, so a claim dropped by
	// attestation itself cannot be masked by the claim below.
	attested := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "get", "id": taskID}))
	if got := attested["claimed_by"]; got != author {
		t.Fatalf("claimed_by after attestation = %v, want %q: attestation dropped the author's claim", got, author)
	}
	e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "claim", "task_id": taskID, "agent_id": author}))
	started := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "update", "id": taskID, "status": "in_progress", "agent_id": author}))
	if started["claimed_by"] != author {
		t.Fatalf("attestation lost author claim: %+v", started)
	}

}

// TestE2EDesignAuthorshipCannotBeAnonymous pins the CLOSURE property that ADR
// 0001 Amendment 1 rests its fail-open on.
//
// The contract ALLOWS an approved design that records no author (UNDETERMINED)
// rather than refusing it, because that evidence was never capturable and
// refusing would permanently block already-deployed work. That accommodation is
// only defensible while the UNDETERMINED population is CLOSED AND SHRINKING —
// the amendment says so in as many words: "The guard IS the argument, not a
// supporting detail." If a new author-less design can still be minted, the
// fail-open stops being a bounded amnesty and becomes a standing bypass of the
// whole control, reachable by simply not claiming the task first.
//
// So this is not a message test. It is the test that keeps the amnesty bounded.
func TestE2EDesignAuthorshipCannotBeAnonymous(t *testing.T) {
	tmpDir := t.TempDir()
	s := e2eutil.StartMCPWithEnv(t, tmpDir+"/test.db", tmpDir)

	projectID := e2eutil.StringField(t, e2eutil.ToolObject(t, s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Anonymous Design Project",
	})), "id")

	taskID := e2eutil.StringField(t, e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Never claimed",
	})), "id")

	// Neither an explicit agent_id nor a claimant exists, so no author can be
	// resolved. The boundary must REFUSE and persist nothing.
	res := e2eutil.ParseToolResult(t, s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "store", "task_id": taskID}, authorshipDesignContent)))
	if !res.IsError {
		t.Fatal("storing a design with no resolvable author should fail; admitting it mints a permanently-UNDETERMINED design, which the authorship check ALLOWS")
	}
	if len(res.Content) == 0 {
		t.Fatal("error response should have content")
	}
	// The refusal must name both remedies. An operator who cannot tell which
	// action to take will reach for the one that works everywhere — not
	// claiming — and that is the path being closed.
	errText := res.Content[0].Text
	for _, want := range []string{"authorship", "agent_id", "claim"} {
		if !strings.Contains(errText, want) {
			t.Errorf("refusal should mention %q so the operator knows the remedy, got: %q", want, errText)
		}
	}

	// Nothing may be persisted by a refused store.
	if got := e2eutil.ParseToolResult(t, s.CallTool("designs", map[string]any{
		"action":  "get_by_task",
		"task_id": taskID,
	})); !got.IsError {
		t.Error("a refused design store must persist nothing, but a design is readable for the task")
	}
}
