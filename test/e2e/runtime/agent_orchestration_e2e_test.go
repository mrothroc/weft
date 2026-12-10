package runtime

import (
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

func startMCPWithUngatedProcess(t *testing.T) *e2eutil.MCPSession {
	t.Helper()
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	e2eutil.WriteUngatedProcess(t, tmpDir)
	return e2eutil.StartMCPWithEnv(t, db, tmpDir)
}

// TestAgentOrchestrationE2E_MultiAgent verifies that two agents can work on
// separate tasks independently through the full lifecycle: claim -> progress ->
// complete, without cross-contamination.
func TestAgentOrchestrationE2E_MultiAgent(t *testing.T) {
	s := startMCPWithUngatedProcess(t)

	// Step 1: Create a project with 2 tasks.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Multi-Agent Orchestration",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	task1Raw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Agent A Work",
	})
	task1 := e2eutil.ToolObject(t, task1Raw)
	task1ID := e2eutil.StringField(t, task1, "id")

	task2Raw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Agent B Work",
	})
	task2 := e2eutil.ToolObject(t, task2Raw)
	task2ID := e2eutil.StringField(t, task2, "id")

	// Step 2: Agent A claims task 1, Agent B claims task 2.
	claimA := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  task1ID,
		"agent_id": "agent-alpha",
	})
	claimedA := e2eutil.ToolObject(t, claimA)
	if claimedA["status"] != "claimed" {
		t.Errorf("task1 status after claim = %v, want claimed", claimedA["status"])
	}
	if claimedA["claimed_by"] != "agent-alpha" {
		t.Errorf("task1 claimed_by = %v, want agent-alpha", claimedA["claimed_by"])
	}

	claimB := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  task2ID,
		"agent_id": "agent-beta",
	})
	claimedB := e2eutil.ToolObject(t, claimB)
	if claimedB["status"] != "claimed" {
		t.Errorf("task2 status after claim = %v, want claimed", claimedB["status"])
	}
	if claimedB["claimed_by"] != "agent-beta" {
		t.Errorf("task2 claimed_by = %v, want agent-beta", claimedB["claimed_by"])
	}

	// Step 3: Both agents log progress independently.
	progressA := s.CallTool("tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    task1ID,
		"agent_id":   "agent-alpha",
		"percentage": 50,
		"notes":      "Halfway done with feature A",
	})
	progA := e2eutil.ToolObject(t, progressA)
	// Progress logging preserves the claimed status.
	if progA["status"] != "claimed" {
		t.Errorf("task1 status after progress = %v, want claimed", progA["status"])
	}

	progressB := s.CallTool("tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    task2ID,
		"agent_id":   "agent-beta",
		"percentage": 75,
		"notes":      "Nearly done with feature B",
	})
	progB := e2eutil.ToolObject(t, progressB)
	if progB["status"] != "claimed" {
		t.Errorf("task2 status after progress = %v, want claimed", progB["status"])
	}

	// Step 4: Each agent enters work and completes their task.
	mcpEnterWork(t, s, task1ID, "agent-alpha")
	completeA := s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  task1ID,
		"agent_id": "agent-alpha",
		"summary":  "Feature A implemented and tested",
	})
	completedA := e2eutil.ToolObject(t, completeA)
	if completedA["status"] != "completed" {
		t.Errorf("task1 status after complete = %v, want completed", completedA["status"])
	}
	if completedA["completed_at"] == nil || completedA["completed_at"] == "" {
		t.Error("task1 completed_at should be set")
	}

	mcpEnterWork(t, s, task2ID, "agent-beta")
	completeB := s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  task2ID,
		"agent_id": "agent-beta",
		"summary":  "Feature B implemented and tested",
	})
	completedB := e2eutil.ToolObject(t, completeB)
	if completedB["status"] != "completed" {
		t.Errorf("task2 status after complete = %v, want completed", completedB["status"])
	}
	if completedB["completed_at"] == nil || completedB["completed_at"] == "" {
		t.Error("task2 completed_at should be set")
	}

	// Step 5: Verify both tasks are completed via get.
	getA := s.CallTool("tasks", map[string]any{"action": "get", "id": task1ID})
	fetchedA := e2eutil.ToolObject(t, getA)
	if fetchedA["status"] != "completed" {
		t.Errorf("fetched task1 status = %v, want completed", fetchedA["status"])
	}

	getB := s.CallTool("tasks", map[string]any{"action": "get", "id": task2ID})
	fetchedB := e2eutil.ToolObject(t, getB)
	if fetchedB["status"] != "completed" {
		t.Errorf("fetched task2 status = %v, want completed", fetchedB["status"])
	}

	// Step 6: Verify no cross-contamination via work logs.
	logsA := s.CallTool("tasks", map[string]any{
		"action":  "list_work_logs",
		"task_id": task1ID,
	})
	workLogsA := e2eutil.ToolArray(t, logsA)
	for _, entry := range workLogsA {
		if entry["agent_name"] != "agent-alpha" {
			t.Errorf("task1 work log has agent %v, want agent-alpha", entry["agent_name"])
		}
	}
	// Should have at least claim + progress + complete = 3 entries.
	if len(workLogsA) < 3 {
		t.Errorf("task1 should have at least 3 work log entries, got %d", len(workLogsA))
	}

	logsB := s.CallTool("tasks", map[string]any{
		"action":  "list_work_logs",
		"task_id": task2ID,
	})
	workLogsB := e2eutil.ToolArray(t, logsB)
	for _, entry := range workLogsB {
		if entry["agent_name"] != "agent-beta" {
			t.Errorf("task2 work log has agent %v, want agent-beta", entry["agent_name"])
		}
	}
	if len(workLogsB) < 3 {
		t.Errorf("task2 should have at least 3 work log entries, got %d", len(workLogsB))
	}
}

// TestAgentOrchestrationE2E_DesignWorkflow tests the full design lifecycle:
// create task -> set needs_design -> store design (auto-transitions to design_ready)
// -> approve design by independent attestation
// -> claim -> complete.
func TestAgentOrchestrationE2E_DesignWorkflow(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	e2eutil.WriteUngatedProcess(t, tmpDir)
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir)

	// Step 1: Create project and task.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Design Workflow Project",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	taskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Design-gated feature",
	})
	task := e2eutil.ToolObject(t, taskRaw)
	taskID := e2eutil.StringField(t, task, "id")

	if task["status"] != "todo" {
		t.Errorf("initial status = %v, want todo", task["status"])
	}

	// Step 2: Transition task to needs_design.
	updateRaw := s.CallTool("tasks", map[string]any{
		"action": "update",
		"id":     taskID,
		"status": "needs_design",
	})
	updated := e2eutil.ToolObject(t, updateRaw)
	if updated["status"] != "needs_design" {
		t.Errorf("status after update = %v, want needs_design", updated["status"])
	}

	// Step 3: Claim the design work so the design author is the same agent that
	// holds the task while producing it.
	designClaimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "e2e-design-workflow-agent",
	})
	designClaimed := e2eutil.ToolObject(t, designClaimRaw)
	if designClaimed["status"] != "claimed" {
		t.Errorf("status after design claim = %v, want claimed", designClaimed["status"])
	}

	// Step 4: Store a design for the task. This should auto-transition
	// the task from needs_design -> design_ready.
	designRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID}, authorshipDesignContent))
	design := e2eutil.ToolObject(t, designRaw)
	if design["task_id"] != taskID {
		t.Errorf("design task_id = %v, want %v", design["task_id"], taskID)
	}

	// Step 5: Verify task auto-transitioned to design_ready.
	getAfterDesign := s.CallTool("tasks", map[string]any{"action": "get", "id": taskID})
	afterDesign := e2eutil.ToolObject(t, getAfterDesign)
	if afterDesign["status"] != "design_ready" {
		t.Errorf("task status after design stored = %v, want design_ready", afterDesign["status"])
	}

	// Step 6: Record independent approval before entering work.
	review := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "review", "task_id": taskID}))
	attestE2EDesign(t, s, taskID, review)

	// Step 7: Claim the task (ready_for_implementation -> claimed is valid).
	claimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "e2e-design-workflow-agent",
	})
	claimed := e2eutil.ToolObject(t, claimRaw)
	if claimed["status"] != "claimed" {
		t.Errorf("status after claim = %v, want claimed", claimed["status"])
	}

	// Step 8: Enter work and complete the task.
	mcpEnterWork(t, s, taskID, "e2e-design-workflow-agent")
	completeRaw := s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  taskID,
		"agent_id": "e2e-design-workflow-agent",
		"summary":  "Implemented approved design",
	})
	completed := e2eutil.ToolObject(t, completeRaw)
	if completed["status"] != "completed" {
		t.Errorf("status after complete = %v, want completed", completed["status"])
	}

	// Step 9: Verify the design is still associated with the task.
	designGetRaw := s.CallTool("designs", map[string]any{
		"action":  "get_by_task",
		"task_id": taskID,
	})
	designFetched := e2eutil.ToolObject(t, designGetRaw)
	if designFetched["task_id"] != taskID {
		t.Errorf("design still linked: task_id = %v, want %v", designFetched["task_id"], taskID)
	}
}

// TestAgentOrchestrationE2E_DesignRejection tests that a rejected design
// sends the task back to needs_design status, and a revised design can
// move it forward again.
func TestAgentOrchestrationE2E_DesignRejection(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	e2eutil.WriteUngatedProcess(t, tmpDir)
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir)

	// Create project and task.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Design Rejection Project",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	taskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Rejected design task",
	})
	task := e2eutil.ToolObject(t, taskRaw)
	taskID := e2eutil.StringField(t, task, "id")

	// Move to needs_design -> store design -> design_ready.
	s.CallTool("tasks", map[string]any{
		"action": "update", "id": taskID, "status": "needs_design",
	})
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "e2e-design-revision-agent",
	})
	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID}, authorshipDesignContent))

	// Verify we're at design_ready.
	getRaw := s.CallTool("tasks", map[string]any{"action": "get", "id": taskID})
	afterDesign := e2eutil.ToolObject(t, getRaw)
	if afterDesign["status"] != "design_ready" {
		t.Fatalf("expected design_ready, got %v", afterDesign["status"])
	}

	// Simulate review rejection: design_ready -> needs_design.
	rejectRaw := s.CallTool("tasks", map[string]any{
		"action": "update", "id": taskID, "status": "needs_design",
	})
	rejected := e2eutil.ToolObject(t, rejectRaw)
	if rejected["status"] != "needs_design" {
		t.Errorf("status after rejection = %v, want needs_design", rejected["status"])
	}

	// Delete old design and submit revised design.
	designGetRaw := s.CallTool("designs", map[string]any{
		"action": "get_by_task", "task_id": taskID,
	})
	oldDesign := e2eutil.ToolObject(t, designGetRaw)
	s.CallTool("designs", map[string]any{
		"action": "delete", "id": e2eutil.StringField(t, oldDesign, "id"),
	})

	// Reclaim the revision work before creating its replacement design. The
	// rejection transition intentionally returned the task to needs_design.
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "e2e-design-revision-agent",
	})

	// Create revised design.
	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID}, authorshipDesignContent+"\n"))

	// Verify auto-transition back to design_ready.
	getRaw2 := s.CallTool("tasks", map[string]any{"action": "get", "id": taskID})
	afterRevision := e2eutil.ToolObject(t, getRaw2)
	if afterRevision["status"] != "design_ready" {
		t.Errorf("status after revision = %v, want design_ready", afterRevision["status"])
	}

	// Record independent approval of the replacement before completion.
	review := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "review", "task_id": taskID}))
	attestE2EDesign(t, s, taskID, review)
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "e2e-design-revision-agent",
	})
	mcpEnterWork(t, s, taskID, "e2e-design-revision-agent")
	completeRaw := s.CallTool("tasks", map[string]any{
		"action": "complete", "task_id": taskID, "agent_id": "e2e-design-revision-agent",
		"summary": "Revised design implemented",
	})
	final := e2eutil.ToolObject(t, completeRaw)
	if final["status"] != "completed" {
		t.Errorf("final status = %v, want completed", final["status"])
	}
}

// TestAgentOrchestrationE2E_WorkLogs verifies that work logs accurately track
// events per agent and per task, with no cross-contamination.
func TestAgentOrchestrationE2E_WorkLogs(t *testing.T) {
	s := startMCPWithUngatedProcess(t)

	// Create a project with 2 tasks.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Work Log Tracking",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	task1Raw := s.CallTool("tasks", map[string]any{
		"action": "create", "project_id": projectID, "name": "Log Task 1",
	})
	task1 := e2eutil.ToolObject(t, task1Raw)
	task1ID := e2eutil.StringField(t, task1, "id")

	task2Raw := s.CallTool("tasks", map[string]any{
		"action": "create", "project_id": projectID, "name": "Log Task 2",
	})
	task2 := e2eutil.ToolObject(t, task2Raw)
	task2ID := e2eutil.StringField(t, task2, "id")

	// Agent A logs progress, enters work and completes task 1.
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": task1ID, "agent_id": "logger-alpha",
	})
	s.CallTool("tasks", map[string]any{
		"action": "log_progress", "task_id": task1ID, "agent_id": "logger-alpha",
		"percentage": 50, "notes": "Alpha halfway",
	})
	mcpEnterWork(t, s, task1ID, "logger-alpha")
	s.CallTool("tasks", map[string]any{
		"action": "complete", "task_id": task1ID, "agent_id": "logger-alpha",
		"summary": "Alpha done",
	})

	// Agent B logs two progress updates, enters work and completes task 2.
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": task2ID, "agent_id": "logger-beta",
	})
	s.CallTool("tasks", map[string]any{
		"action": "log_progress", "task_id": task2ID, "agent_id": "logger-beta",
		"percentage": 30, "notes": "Beta 30%",
	})
	s.CallTool("tasks", map[string]any{
		"action": "log_progress", "task_id": task2ID, "agent_id": "logger-beta",
		"percentage": 80, "notes": "Beta 80%",
	})
	mcpEnterWork(t, s, task2ID, "logger-beta")
	s.CallTool("tasks", map[string]any{
		"action": "complete", "task_id": task2ID, "agent_id": "logger-beta",
		"summary": "Beta done",
	})

	// Query work logs for task 1 -- should only show Agent A entries.
	logs1Raw := s.CallTool("tasks", map[string]any{
		"action": "list_work_logs", "task_id": task1ID,
	})
	logs1 := e2eutil.ToolArray(t, logs1Raw)

	// Expect: claim + progress + complete = 3.
	if len(logs1) != 3 {
		t.Errorf("task1 work logs: expected 3, got %d", len(logs1))
	}
	for i, entry := range logs1 {
		if entry["agent_name"] != "logger-alpha" {
			t.Errorf("task1 log[%d] agent_name = %v, want logger-alpha", i, entry["agent_name"])
		}
		if entry["task_id"] != task1ID {
			t.Errorf("task1 log[%d] task_id = %v, want %s", i, entry["task_id"], task1ID)
		}
	}

	// Verify event types are present for task 1.
	eventTypes1 := make(map[string]bool)
	for _, entry := range logs1 {
		eventTypes1[e2eutil.StringField(t, entry, "event_type")] = true
	}
	for _, expected := range []string{"claim", "progress", "complete"} {
		if !eventTypes1[expected] {
			t.Errorf("task1 work logs missing event_type %q", expected)
		}
	}

	// Query work logs for task 2 -- should only show Agent B entries.
	logs2Raw := s.CallTool("tasks", map[string]any{
		"action": "list_work_logs", "task_id": task2ID,
	})
	logs2 := e2eutil.ToolArray(t, logs2Raw)

	// Expect: claim + progress + progress + complete = 4.
	if len(logs2) != 4 {
		t.Errorf("task2 work logs: expected 4, got %d", len(logs2))
	}
	for i, entry := range logs2 {
		if entry["agent_name"] != "logger-beta" {
			t.Errorf("task2 log[%d] agent_name = %v, want logger-beta", i, entry["agent_name"])
		}
		if entry["task_id"] != task2ID {
			t.Errorf("task2 log[%d] task_id = %v, want %s", i, entry["task_id"], task2ID)
		}
	}

	// Verify event types are present for task 2 (should have 2 progress entries).
	progressCount := 0
	for _, entry := range logs2 {
		if e2eutil.StringField(t, entry, "event_type") == "progress" {
			progressCount++
		}
	}
	if progressCount != 2 {
		t.Errorf("task2 should have 2 progress entries, got %d", progressCount)
	}

	// Verify progress notes contain the expected content.
	foundAlphaNote := false
	for _, entry := range logs1 {
		if e2eutil.StringField(t, entry, "event_type") == "progress" &&
			strings.Contains(e2eutil.StringField(t, entry, "summary"), "Alpha halfway") {
			foundAlphaNote = true
		}
	}
	if !foundAlphaNote {
		t.Error("task1 progress entry should contain 'Alpha halfway' in summary")
	}

	foundBetaNotes := 0
	for _, entry := range logs2 {
		if e2eutil.StringField(t, entry, "event_type") == "progress" {
			summary := e2eutil.StringField(t, entry, "summary")
			if strings.Contains(summary, "Beta 30%") || strings.Contains(summary, "Beta 80%") {
				foundBetaNotes++
			}
		}
	}
	if foundBetaNotes != 2 {
		t.Errorf("task2 should have 2 progress entries with notes, got %d", foundBetaNotes)
	}
}

// TestAgentOrchestrationE2E_ClaimConflict verifies that a second agent cannot
// claim a task that is already claimed.
func TestAgentOrchestrationE2E_ClaimConflict(t *testing.T) {
	s := startMCPWithUngatedProcess(t)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "Conflict Project", "Contested Task")

	// Agent A claims the task.
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "first-agent",
	})

	// Agent B attempts to claim the same task -- should get an error.
	conflictRaw := s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "second-agent",
	})
	result := e2eutil.ParseToolResult(t, conflictRaw)
	if !result.IsError {
		t.Fatal("claiming an already-claimed task should return isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "conflict") {
		t.Errorf("error should mention 'conflict', got: %+v", result.Content)
	}
}

// TestAgentOrchestrationE2E_ReleaseAndReclaim verifies that a released task
// can be claimed by another agent.
func TestAgentOrchestrationE2E_ReleaseAndReclaim(t *testing.T) {
	s := startMCPWithUngatedProcess(t)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "Release Project", "Releasable Task")

	// Agent A claims the task.
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "agent-one",
	})

	// Agent A releases the task.
	releaseRaw := s.CallTool("tasks", map[string]any{
		"action":   "release",
		"task_id":  taskID,
		"agent_id": "agent-one",
		"reason":   "need to work on something else",
	})
	released := e2eutil.ToolObject(t, releaseRaw)
	if released["status"] != "todo" {
		t.Errorf("status after release = %v, want todo", released["status"])
	}

	// Agent B claims the now-released task.
	claimB := s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "agent-two",
	})
	claimedB := e2eutil.ToolObject(t, claimB)
	if claimedB["status"] != "claimed" {
		t.Errorf("status after reclaim = %v, want claimed", claimedB["status"])
	}
	if claimedB["claimed_by"] != "agent-two" {
		t.Errorf("claimed_by = %v, want agent-two", claimedB["claimed_by"])
	}

	// Verify work logs show both agents' activity.
	logsRaw := s.CallTool("tasks", map[string]any{
		"action": "list_work_logs", "task_id": taskID,
	})
	logs := e2eutil.ToolArray(t, logsRaw)

	agents := make(map[string]bool)
	for _, entry := range logs {
		agents[e2eutil.StringField(t, entry, "agent_name")] = true
	}
	if !agents["agent-one"] {
		t.Error("work logs should contain agent-one entries")
	}
	if !agents["agent-two"] {
		t.Error("work logs should contain agent-two entries")
	}
}

// TestAgentOrchestrationE2E_WrongAgentCantProgress verifies that an agent
// who did not claim a task cannot log progress on it.
func TestAgentOrchestrationE2E_WrongAgentCantProgress(t *testing.T) {
	s := startMCPWithUngatedProcess(t)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "Wrong Agent Project", "Protected Task")

	// Agent A claims.
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "owner-agent",
	})

	// Agent B tries to log progress -- should fail.
	raw := s.CallTool("tasks", map[string]any{
		"action": "log_progress", "task_id": taskID, "agent_id": "intruder-agent",
		"percentage": 50,
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("wrong agent logging progress should return isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "forbidden") {
		t.Errorf("error should mention 'forbidden', got: %+v", result.Content)
	}
}

// TestAgentOrchestrationE2E_WrongAgentCantComplete verifies that an agent
// who did not claim a task cannot complete it.
func TestAgentOrchestrationE2E_WrongAgentCantComplete(t *testing.T) {
	s := startMCPWithUngatedProcess(t)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "Wrong Complete Project", "Protected Complete Task")

	// Agent A claims.
	s.CallTool("tasks", map[string]any{
		"action": "claim", "task_id": taskID, "agent_id": "real-owner",
	})

	// Agent B tries to complete -- should fail.
	raw := s.CallTool("tasks", map[string]any{
		"action": "complete", "task_id": taskID, "agent_id": "impostor",
		"summary": "stealing credit",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("wrong agent completing should return isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "forbidden") {
		t.Errorf("error should mention 'forbidden', got: %+v", result.Content)
	}
}
