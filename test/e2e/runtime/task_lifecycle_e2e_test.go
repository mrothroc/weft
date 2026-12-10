package runtime

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// mcpCreateProjectAndTask creates a project and a task via MCP, returning the
// MCP session, project ID, and task ID. The task starts in "todo" status.
func mcpCreateProjectAndTask(t *testing.T, s *e2eutil.MCPSession, taskTitle string) (projectID, taskID string) {
	t.Helper()

	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Lifecycle Test Project",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID = e2eutil.StringField(t, proj, "id")

	taskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       taskTitle,
	})
	task := e2eutil.ToolObject(t, taskRaw)
	taskID = e2eutil.StringField(t, task, "id")

	// Verify initial status is "todo".
	if task["status"] != "todo" {
		t.Fatalf("expected initial status todo, got %v", task["status"])
	}

	return projectID, taskID
}

// mcpGetTask fetches a task via MCP and returns the parsed JSON.
func mcpGetTask(t *testing.T, s *e2eutil.MCPSession, taskID string) map[string]any {
	t.Helper()
	raw := s.CallTool("tasks", map[string]any{
		"action": "get",
		"id":     taskID,
	})
	result := e2eutil.ParseToolResult(t, raw)
	if result.IsError {
		t.Fatalf("get task %s returned error: %s", taskID, result.Content[0].Text)
	}
	task := e2eutil.ToolObject(t, raw)
	return task
}

func mcpEnterWork(t *testing.T, s *e2eutil.MCPSession, taskID, agentID string) {
	t.Helper()
	task := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{
		"action":   "update",
		"id":       taskID,
		"status":   "in_progress",
		"agent_id": agentID,
	}))
	if task["status"] != "in_progress" {
		t.Fatalf("task %s status after work entry = %v, want in_progress", taskID, task["status"])
	}
}

func TestTaskLifecycleE2E_HappyPath(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := mcpCreateProjectAndTask(t, s, "Happy Path Task")

	// Step 1: Claim the task.
	claimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
	})
	claimResult := e2eutil.ParseToolResult(t, claimRaw)
	if claimResult.IsError {
		t.Fatalf("claim failed: %s", claimResult.Content[0].Text)
	}
	claimed := e2eutil.ToolObject(t, claimRaw)
	if claimed["status"] != "claimed" {
		t.Errorf("after claim, status = %v, want claimed", claimed["status"])
	}
	if claimed["claimed_by"] != "agent-alpha" {
		t.Errorf("claimed_by = %v, want agent-alpha", claimed["claimed_by"])
	}
	if claimed["claimed_at"] == nil || claimed["claimed_at"] == "" {
		t.Error("claimed_at should be set after claiming")
	}

	// Step 2: Log progress at 50%.
	prog50Raw := s.CallTool("tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    taskID,
		"agent_id":   "agent-alpha",
		"percentage": 50,
		"notes":      "halfway there",
	})
	prog50Result := e2eutil.ParseToolResult(t, prog50Raw)
	if prog50Result.IsError {
		t.Fatalf("log_progress 50%% failed: %s", prog50Result.Content[0].Text)
	}
	prog50 := e2eutil.ToolObject(t, prog50Raw)
	// Progress logging preserves the claimed status.
	if prog50["status"] != "claimed" {
		t.Errorf("after first progress, status = %v, want claimed", prog50["status"])
	}

	// Step 3: Log progress at 100%.
	prog100Raw := s.CallTool("tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    taskID,
		"agent_id":   "agent-alpha",
		"percentage": 100,
		"notes":      "done implementing",
	})
	prog100Result := e2eutil.ParseToolResult(t, prog100Raw)
	if prog100Result.IsError {
		t.Fatalf("log_progress 100%% failed: %s", prog100Result.Content[0].Text)
	}

	// Step 4: Enter work before completing.
	mcpEnterWork(t, s, taskID, "agent-alpha")
	completeRaw := s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
		"summary":  "Feature implemented and tested",
	})
	completeResult := e2eutil.ParseToolResult(t, completeRaw)
	if completeResult.IsError {
		t.Fatalf("complete failed: %s", completeResult.Content[0].Text)
	}
	completed := e2eutil.ToolObject(t, completeRaw)
	if completed["status"] != "completed" {
		t.Errorf("after complete, status = %v, want completed", completed["status"])
	}
	if completed["completed_at"] == nil || completed["completed_at"] == "" {
		t.Error("completed_at should be set after completion")
	}

	// Step 5: Verify via get.
	fetched := mcpGetTask(t, s, taskID)
	if fetched["status"] != "completed" {
		t.Errorf("fetched status = %v, want completed", fetched["status"])
	}
	if fetched["completed_at"] == nil || fetched["completed_at"] == "" {
		t.Error("fetched completed_at should be set")
	}

	// Step 6: Verify work logs exist.
	logsRaw := s.CallTool("tasks", map[string]any{
		"action":  "list_work_logs",
		"task_id": taskID,
	})
	logsResult := e2eutil.ParseToolResult(t, logsRaw)
	if logsResult.IsError {
		t.Fatalf("list_work_logs failed: %s", logsResult.Content[0].Text)
	}
	logs := e2eutil.ToolArray(t, logsRaw)

	// We expect at least 4 work log entries: claim, progress(50), progress(100), complete.
	if len(logs) < 4 {
		t.Errorf("expected at least 4 work log entries, got %d", len(logs))
	}

	// Verify event types are present.
	eventTypes := make(map[string]bool)
	for _, log := range logs {
		et, _ := log["event_type"].(string)
		eventTypes[et] = true
	}
	for _, expected := range []string{"claim", "progress", "complete"} {
		if !eventTypes[expected] {
			t.Errorf("work logs missing event_type %q; got types: %v", expected, eventTypes)
		}
	}
}

func TestTaskLifecycleE2E_ReleaseAndReclaim(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := mcpCreateProjectAndTask(t, s, "Release and Reclaim Task")

	// Step 1: Claim task with agent-alpha.
	claimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
	})
	claimResult := e2eutil.ParseToolResult(t, claimRaw)
	if claimResult.IsError {
		t.Fatalf("claim by agent-alpha failed: %s", claimResult.Content[0].Text)
	}

	// Step 2: Release task.
	releaseRaw := s.CallTool("tasks", map[string]any{
		"action":   "release",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
		"reason":   "switching to other work",
	})
	releaseResult := e2eutil.ParseToolResult(t, releaseRaw)
	if releaseResult.IsError {
		t.Fatalf("release failed: %s", releaseResult.Content[0].Text)
	}
	released := e2eutil.ToolObject(t, releaseRaw)
	if released["status"] != "todo" {
		t.Errorf("after release, status = %v, want todo", released["status"])
	}
	if released["claimed_by"] != "" {
		t.Errorf("after release, claimed_by should be empty, got %v", released["claimed_by"])
	}

	// Step 3: Verify via get.
	fetched := mcpGetTask(t, s, taskID)
	if fetched["status"] != "todo" {
		t.Errorf("fetched status = %v, want todo", fetched["status"])
	}

	// Step 4: Claim with a different agent (agent-beta).
	reclaimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-beta",
	})
	reclaimResult := e2eutil.ParseToolResult(t, reclaimRaw)
	if reclaimResult.IsError {
		t.Fatalf("reclaim by agent-beta failed: %s", reclaimResult.Content[0].Text)
	}
	reclaimed := e2eutil.ToolObject(t, reclaimRaw)
	if reclaimed["claimed_by"] != "agent-beta" {
		t.Errorf("after reclaim, claimed_by = %v, want agent-beta", reclaimed["claimed_by"])
	}
	if reclaimed["status"] != "claimed" {
		t.Errorf("after reclaim, status = %v, want claimed", reclaimed["status"])
	}
}

func TestTaskLifecycleE2E_ClaimConflict(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := mcpCreateProjectAndTask(t, s, "Conflict Task")

	// Claim with agent-alpha.
	claimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
	})
	claimResult := e2eutil.ParseToolResult(t, claimRaw)
	if claimResult.IsError {
		t.Fatalf("initial claim failed: %s", claimResult.Content[0].Text)
	}

	// Attempt to claim with agent-beta — should fail with conflict.
	conflictRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-beta",
	})
	conflictResult := e2eutil.ParseToolResult(t, conflictRaw)
	if !conflictResult.IsError {
		t.Fatal("second claim should fail with conflict")
	}
	errorText := conflictResult.Content[0].Text
	if !strings.Contains(errorText, "conflict") {
		t.Errorf("error should contain 'conflict', got: %s", errorText)
	}
}

func TestTaskLifecycleE2E_ReleaseByWrongAgent(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := mcpCreateProjectAndTask(t, s, "Wrong Agent Release Task")

	// Claim with agent-alpha.
	s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
	})

	// Attempt to release with agent-beta — should fail with forbidden.
	releaseRaw := s.CallTool("tasks", map[string]any{
		"action":   "release",
		"task_id":  taskID,
		"agent_id": "agent-beta",
		"reason":   "trying to steal",
	})
	releaseResult := e2eutil.ParseToolResult(t, releaseRaw)
	if !releaseResult.IsError {
		t.Fatal("release by wrong agent should fail")
	}
	errorText := releaseResult.Content[0].Text
	if !strings.Contains(errorText, "forbidden") {
		t.Errorf("error should contain 'forbidden', got: %s", errorText)
	}
}

func TestTaskLifecycleE2E_ProgressByWrongAgent(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := mcpCreateProjectAndTask(t, s, "Wrong Agent Progress Task")

	// Claim with agent-alpha.
	s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
	})

	// Attempt to log progress with agent-beta — should fail with forbidden.
	progRaw := s.CallTool("tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    taskID,
		"agent_id":   "agent-beta",
		"percentage": 50,
	})
	progResult := e2eutil.ParseToolResult(t, progRaw)
	if !progResult.IsError {
		t.Fatal("progress by wrong agent should fail")
	}
	errorText := progResult.Content[0].Text
	if !strings.Contains(errorText, "forbidden") {
		t.Errorf("error should contain 'forbidden', got: %s", errorText)
	}
}

func TestTaskLifecycleE2E_CompleteDirectFromClaimed(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := mcpCreateProjectAndTask(t, s, "Direct Complete Task")

	// Claim the task.
	s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
	})

	args := map[string]any{
		"action":   "complete",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
		"summary":  "Quick fix, no progress needed",
	}
	refused := e2eutil.ParseToolResult(t, s.CallTool("tasks", args))
	if !refused.IsError || len(refused.Content) == 0 {
		t.Fatalf("expected a typed refusal when completing directly from claimed, got %+v", refused)
	}
	var envelope struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			ErrorKind string `json:"error_kind"`
		} `json:"details"`
	}
	if err := json.Unmarshal([]byte(refused.Content[0].Text), &envelope); err != nil {
		t.Fatalf("decode completion refusal: %v", err)
	}
	want := fmt.Sprintf("task %s must move to in_progress (or the workflow's work state) after claiming before completing", taskID)
	if envelope.Code != "INVALID_PARAMS" || envelope.Details.ErrorKind != "release_check_required" || envelope.Message != want {
		t.Fatalf("unexpected completion refusal: %s", refused.Content[0].Text)
	}
	if status := mcpGetTask(t, s, taskID)["status"]; status != "claimed" {
		t.Fatalf("refused completion changed task status to %v", status)
	}

	// No progress log is needed once the task has entered work.
	mcpEnterWork(t, s, taskID, "agent-alpha")
	completed := e2eutil.ToolObject(t, s.CallTool("tasks", args))
	if completed["status"] != "completed" {
		t.Errorf("status = %v, want completed", completed["status"])
	}
	if completed["completed_at"] == nil || completed["completed_at"] == "" {
		t.Error("completed_at should be set")
	}
}

func TestTaskLifecycleE2E_Timeout(t *testing.T) {
	// Testing actual 30-min timeout in E2E is impractical.
	// Instead, we test the release-and-reclaim pattern which is what
	// ReclaimTimedOutTasks effectively does (revert to todo + clear claim fields).
	//
	// This test verifies: claim -> release (simulating timeout) -> re-claim by different agent.
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := mcpCreateProjectAndTask(t, s, "Timeout Simulation Task")

	// Claim with agent-alpha.
	claimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
	})
	claimResult := e2eutil.ParseToolResult(t, claimRaw)
	if claimResult.IsError {
		t.Fatalf("claim failed: %s", claimResult.Content[0].Text)
	}

	// Simulate timeout: release the task (in production, ReclaimTimedOutTasks does this).
	releaseRaw := s.CallTool("tasks", map[string]any{
		"action":   "release",
		"task_id":  taskID,
		"agent_id": "agent-alpha",
		"reason":   "simulated timeout",
	})
	releaseResult := e2eutil.ParseToolResult(t, releaseRaw)
	if releaseResult.IsError {
		t.Fatalf("release failed: %s", releaseResult.Content[0].Text)
	}

	// Verify task is back to todo.
	fetched := mcpGetTask(t, s, taskID)
	if fetched["status"] != "todo" {
		t.Errorf("after timeout release, status = %v, want todo", fetched["status"])
	}

	// Different agent re-claims.
	reclaimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-beta",
	})
	reclaimResult := e2eutil.ParseToolResult(t, reclaimRaw)
	if reclaimResult.IsError {
		t.Fatalf("reclaim failed: %s", reclaimResult.Content[0].Text)
	}
	reclaimed := e2eutil.ToolObject(t, reclaimRaw)
	if reclaimed["claimed_by"] != "agent-beta" {
		t.Errorf("after reclaim, claimed_by = %v, want agent-beta", reclaimed["claimed_by"])
	}

	// Agent-beta enters work and completes the task.
	mcpEnterWork(t, s, taskID, "agent-beta")
	completeRaw := s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  taskID,
		"agent_id": "agent-beta",
		"summary":  "Completed after timeout reclaim",
	})
	completeResult := e2eutil.ParseToolResult(t, completeRaw)
	if completeResult.IsError {
		t.Fatalf("complete after reclaim failed: %s", completeResult.Content[0].Text)
	}
	completed := e2eutil.ToolObject(t, completeRaw)
	if completed["status"] != "completed" {
		t.Errorf("final status = %v, want completed", completed["status"])
	}

	// Verify work logs show the full history.
	logsRaw := s.CallTool("tasks", map[string]any{
		"action":  "list_work_logs",
		"task_id": taskID,
	})
	logs := e2eutil.ToolArray(t, logsRaw)
	// Expect: claim(alpha), release(alpha), claim(beta), complete(beta) = 4 minimum.
	if len(logs) < 4 {
		t.Errorf("expected at least 4 work log entries, got %d", len(logs))
	}
}

func TestTaskLifecycleE2E_CLI(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Step 1: Create a project.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "CLI Lifecycle Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// Step 2: Create a task.
	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "CLI Lifecycle Task")
	taskID := e2eutil.ExtractID(t, taskOut)
	if !strings.Contains(taskOut, "todo") {
		t.Errorf("new task should have status todo, got: %q", taskOut)
	}

	// Step 3: Claim the task.
	claimOut, _, err := e2eutil.RunCLI(t, db, "tasks", "claim", taskID, "--agent-id", "cli-agent")
	if err != nil {
		t.Fatalf("claim task: %v", err)
	}
	if !strings.Contains(claimOut, "claimed") {
		t.Errorf("after claim, output should contain 'claimed', got: %q", claimOut)
	}
	if !strings.Contains(claimOut, "cli-agent") {
		t.Errorf("after claim, output should contain agent name, got: %q", claimOut)
	}

	// Step 4: Log progress.
	progOut, _, err := e2eutil.RunCLI(t, db, "tasks", "log_progress", taskID, "--agent-id", "cli-agent", "--percentage", "50", "--notes", "halfway")
	if err != nil {
		t.Fatalf("progress: %v", err)
	}
	if !strings.Contains(progOut, "claimed") {
		t.Errorf("after progress, output should contain 'claimed', got: %q", progOut)
	}

	// Step 5: Enter work and complete the task.
	if _, stderr, err := e2eutil.RunCLI(t, db, "tasks", "update", taskID, "--status", "in_progress", "--agent-id", "cli-agent"); err != nil {
		t.Fatalf("enter work: %v\nstderr: %s", err, stderr)
	}
	completeOut, _, err := e2eutil.RunCLI(t, db, "tasks", "complete", taskID, "--agent-id", "cli-agent", "--summary", "All done via CLI")
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if !strings.Contains(completeOut, "completed") {
		t.Errorf("after complete, output should contain 'completed', got: %q", completeOut)
	}
	// The proxy emits JSON, so the completed-at timestamp appears as
	// "completed_at":"<RFC3339>" rather than the legacy "Completed:" tabwriter line.
	if !strings.Contains(completeOut, `"completed_at":"`) {
		t.Errorf("after complete, output should contain completed_at JSON field, got: %q", completeOut)
	}

	// Step 6: Verify via get.
	getOut, _, err := e2eutil.RunCLI(t, db, "tasks", "get", taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if !strings.Contains(getOut, "completed") {
		t.Errorf("get should show completed status, got: %q", getOut)
	}
}

func TestTaskLifecycleE2E_CLI_ClaimAndRelease(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create project and task.
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "CLI Release Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "CLI Release Task")
	taskID := e2eutil.ExtractID(t, taskOut)

	// Claim.
	claimOut, _, err := e2eutil.RunCLI(t, db, "tasks", "claim", taskID, "--agent-id", "agent-one")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if !strings.Contains(claimOut, "claimed") {
		t.Errorf("claim output should contain 'claimed', got: %q", claimOut)
	}

	// Release.
	releaseOut, _, err := e2eutil.RunCLI(t, db, "tasks", "release", taskID, "--agent-id", "agent-one", "--reason", "need to switch tasks")
	if err != nil {
		t.Fatalf("release: %v", err)
	}
	if !strings.Contains(releaseOut, "todo") {
		t.Errorf("after release, output should contain 'todo', got: %q", releaseOut)
	}

	// Verify task is back to todo.
	getOut, _, err := e2eutil.RunCLI(t, db, "tasks", "get", taskID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !strings.Contains(getOut, "todo") {
		t.Errorf("task should be back to todo, got: %q", getOut)
	}
}

func TestTaskLifecycleE2E_CLI_ClaimConflict(t *testing.T) {
	db := e2eutil.TestDB(t)

	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "CLI Conflict Project")
	projectID := e2eutil.ExtractID(t, projOut)

	taskOut := e2eutil.MustRunCLI(t, db, "tasks", "create", "--project-id", projectID, "--name", "CLI Conflict Task")
	taskID := e2eutil.ExtractID(t, taskOut)

	// First claim succeeds.
	_, _, err := e2eutil.RunCLI(t, db, "tasks", "claim", taskID, "--agent-id", "agent-one")
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}

	// Second claim by different agent should fail.
	_, stderr, err := e2eutil.RunCLI(t, db, "tasks", "claim", taskID, "--agent-id", "agent-two")
	if err == nil {
		t.Fatal("second claim should fail")
	}
	if !strings.Contains(stderr, "conflict") {
		t.Errorf("stderr should mention conflict, got: %q", stderr)
	}
}
