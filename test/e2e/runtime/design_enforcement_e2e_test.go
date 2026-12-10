package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// writeEnforcedProcess writes a process.yaml to dir/.weft/ that uses the full
// software-engineering states but enforces design gating: needs_design can
// only transition to design_ready (not directly to claimed). This means a task
// in needs_design cannot be claimed until the design flow completes
// (design_ready -> ready_for_implementation -> claimed).
//
// The needs_design state declares `executor_action: design` and deliberately
// omits `claimable`. That pairing is HOW a process expresses "this is the
// design stage, and it is locked": the prerequisite policy reads the declared
// state metadata, never the state NAME (core/process.State documents that core
// never matches names like "claimed", and name inference was removed in R2.5).
// A process that declared `claimable: true` here would be opting INTO the
// bundled software-engineering behavior, where an executor is dispatched to the
// design stage to WRITE the design.
//
// Before the prerequisite policy became definition-driven, this fixture omitted
// executor_action entirely and the refusal came from a hardcoded needs_design
// state-name check — so the test passed for a reason its own comment did not
// describe.
func writeEnforcedProcess(t *testing.T, dir string) {
	t.Helper()
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `process:
  name: software-engineering-enforced
  version: "1.0"
  description: "Design-enforced: needs_design cannot transition to claimed"

states:
  - name: todo
  - name: claimed
  - name: needs_design
    executor_action: design
  - name: design_ready
  - name: ready_for_implementation
  - name: in_progress
  - name: completed
    terminal: true
    terminal_kind: success
  - name: cancelled
    terminal: true
    terminal_kind: failure
  - name: blocked

initial: todo

transitions:
  - from: todo
    to: [claimed, needs_design, blocked]
  - from: claimed
    to: [in_progress, needs_design, todo, blocked]
  - from: in_progress
    to: [completed, blocked, todo]
  - from: needs_design
    to: [design_ready]
  - from: design_ready
    to: [ready_for_implementation, needs_design]
  - from: ready_for_implementation
    to: [claimed, todo]
  - from: blocked
    to: [todo]
  - from: completed
    to: [todo]
  - from: cancelled
    to: [todo]

universal_transitions: [cancelled]

params:
  claim_timeout: 30m
`
	if err := os.WriteFile(filepath.Join(weftDir, "process.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestE2EDesignEnforcementFlow exercises the full design enforcement lifecycle:
//  1. Create project and task
//  2. Claim the task for design work, then update it to needs_design
//  3. Attempt another claim (should fail — process blocks needs_design -> claimed)
//  4. Store design (auto-transitions task to design_ready)
//  5. Approve design (transition to ready_for_implementation)
//  6. Claim again (should succeed from ready_for_implementation)
//  7. Complete task
//
// This validates that the process definition enforces a design gate: tasks
// requiring design approval must go through the full design flow before
// they can be claimed for implementation.
func TestE2EDesignEnforcementFlow(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	writeEnforcedProcess(t, tmpDir)
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir)

	// Step 1: Create a project and task.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Design Enforcement Project",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	taskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Design-enforced task",
	})
	task := e2eutil.ToolObject(t, taskRaw)
	taskID := e2eutil.StringField(t, task, "id")

	if task["status"] != "todo" {
		t.Fatalf("initial status = %v, want todo", task["status"])
	}

	// Step 2: Claim the task while it is still claimable, then transition it to
	// needs_design. The claim survives the design path and supplies authorship;
	// the next step still proves that needs_design itself is not claimable.
	designClaimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "e2e-enforcement-design-author",
	})
	designClaimed := e2eutil.ToolObject(t, designClaimRaw)
	if designClaimed["status"] != "claimed" {
		t.Fatalf("status after design claim = %v, want claimed", designClaimed["status"])
	}

	updateRaw := s.CallTool("tasks", map[string]any{
		"action": "update",
		"id":     taskID,
		"status": "needs_design",
	})
	updated := e2eutil.ToolObject(t, updateRaw)
	if updated["status"] != "needs_design" {
		t.Fatalf("status after update = %v, want needs_design", updated["status"])
	}

	// Step 3: Attempt to claim — should FAIL because this project's process
	// declares needs_design as a design stage (executor_action: design) that is
	// NOT claimable, so an executor cannot be dispatched into it. The task must
	// go through the design approval flow first.
	//
	// Contrast with the bundled software-engineering workflow, where the same
	// state IS claimable: there, claiming needs_design is how an executor is
	// handed the job of WRITING the design, and the approved-design requirement
	// is enforced one edge later at claimed -> in_progress.
	claimBlockedRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "e2e-premature-implementation-agent",
	})
	blockedResult := e2eutil.ParseToolResult(t, claimBlockedRaw)
	if !blockedResult.IsError {
		t.Fatal("claiming a needs_design task should return isError=true, but it succeeded")
	}
	if len(blockedResult.Content) == 0 {
		t.Fatal("error response should have content")
	}
	errorText := blockedResult.Content[0].Text
	if !strings.Contains(errorText, "needs_design") && !strings.Contains(errorText, "transition") {
		t.Errorf("error should mention transition denial, got: %q", errorText)
	}

	// Step 4: Store a design for the task. This should auto-transition
	// the task from needs_design to design_ready.
	designRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID}, authorshipDesignContent))
	design := e2eutil.ToolObject(t, designRaw)
	if design["task_id"] != taskID {
		t.Errorf("design task_id = %v, want %v", design["task_id"], taskID)
	}

	// Verify task auto-transitioned to design_ready.
	getAfterDesign := s.CallTool("tasks", map[string]any{"action": "get", "id": taskID})
	afterDesign := e2eutil.ToolObject(t, getAfterDesign)
	if afterDesign["status"] != "design_ready" {
		t.Fatalf("task status after design stored = %v, want design_ready", afterDesign["status"])
	}

	// Step 5: Record independent approval before entering work.
	review := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "review", "task_id": taskID}))
	attestE2EDesign(t, s, taskID, review)

	// Step 6: Claim the task — should SUCCEED now that design is approved
	// and the task is in ready_for_implementation.
	claimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "e2e-enforcement-design-author",
	})
	claimed := e2eutil.ToolObject(t, claimRaw)
	if claimed["status"] != "claimed" {
		t.Errorf("status after claim = %v, want claimed", claimed["status"])
	}
	if claimed["claimed_by"] != "e2e-enforcement-design-author" {
		t.Errorf("claimed_by = %v, want e2e-enforcement-design-author", claimed["claimed_by"])
	}

	// Step 7: Enter work and complete the task to verify the full lifecycle.
	mcpEnterWork(t, s, taskID, "e2e-enforcement-design-author")
	completeRaw := s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  taskID,
		"agent_id": "e2e-enforcement-design-author",
		"summary":  "Implemented after design enforcement approval",
	})
	completed := e2eutil.ToolObject(t, completeRaw)
	if completed["status"] != "completed" {
		t.Errorf("status after complete = %v, want completed", completed["status"])
	}
	if completed["completed_at"] == nil || completed["completed_at"] == "" {
		t.Error("completed_at should be set")
	}

	// Step 8: Verify the design is still associated with the task.
	designGetRaw := s.CallTool("designs", map[string]any{
		"action":  "get_by_task",
		"task_id": taskID,
	})
	designFetched := e2eutil.ToolObject(t, designGetRaw)
	if designFetched["task_id"] != taskID {
		t.Errorf("design still linked: task_id = %v, want %v", designFetched["task_id"], taskID)
	}
}
