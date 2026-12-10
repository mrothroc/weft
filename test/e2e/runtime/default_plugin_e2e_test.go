package runtime

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestDefaultPlugin_ListShowsEmbedded verifies that the embedded weft-local plugin
// appears in the `weft plugin list` output with the expected metadata.
func TestDefaultPlugin_ListShowsEmbedded(t *testing.T) {
	db := e2eutil.TestDB(t)

	stdout, _, err := e2eutil.RunCLI(t, db, "plugin", "list")
	if err != nil {
		t.Fatalf("plugin list failed: %v", err)
	}

	// The embedded weft-local plugin should appear.
	if !strings.Contains(stdout, "weft-local") {
		t.Errorf("plugin list should include 'weft-local', got:\n%s", stdout)
	}

	// Verify key columns are present.
	if !strings.Contains(stdout, "embedded") {
		t.Errorf("plugin list should show 'embedded' source, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "stdio") {
		t.Errorf("plugin list should show 'stdio' transport, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "gates") {
		t.Errorf("plugin list should show 'gates' component, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "patterns") {
		t.Errorf("plugin list should show 'patterns' component, got:\n%s", stdout)
	}
}

// TestDefaultPlugin_DesignReviewViaPluginGates creates a project, task, and design,
// then runs the local design review to verify that gates routed through the plugin
// system produce a disposition (the local review uses structural/static gates).
func TestDefaultPlugin_DesignReviewViaPluginGates(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create project.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Plugin Gate Design Review",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	// Create task.
	taskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Implement plugin-gated feature",
	})
	task := e2eutil.ToolObject(t, taskRaw)
	taskID := e2eutil.StringField(t, task, "id")

	// Claim the design work before storing its output so authorship resolves
	// from the agent that actually holds the task.
	claimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "e2e-plugin-design-author",
	})
	claimResult := e2eutil.ParseToolResult(t, claimRaw)
	if claimResult.IsError {
		t.Fatalf("claim design task failed: %s", claimResult.Content[0].Text)
	}

	// Store a design.
	designRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID}, e2eutil.ValidDesignContent))
	designResult := e2eutil.ParseToolResult(t, designRaw)
	if designResult.IsError {
		t.Fatalf("create design failed: %s", designResult.Content[0].Text)
	}

	// Run local design review (Mode 1 — no BFF, uses local gates).
	reviewRaw := s.CallTool("designs", map[string]any{
		"action":  "review",
		"task_id": taskID,
	})
	resp := e2eutil.ToolObject(t, reviewRaw)

	status, ok := resp["status"].(string)
	if !ok || status == "" {
		t.Fatalf("review should return a status, got: %v", resp["status"])
	}

	// The status should be one of the valid dispositions.
	validStatuses := map[string]bool{
		"structural_precondition_passed": true,
		"needs_revision":                 true,
		"unable_to_evaluate":             true,
	}
	if !validStatuses[status] {
		t.Errorf("review status = %q, want one of structural_precondition_passed/needs_revision/unable_to_evaluate", status)
	}
}

// TestDefaultPlugin_PlanReviewViaPluginGates creates a release with tasks and runs
// the local plan review and verifies the structural scope and findings.
func TestDefaultPlugin_PlanReviewViaPluginGates(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create project.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Plugin Gate Plan Review",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	// Create release.
	relRaw := s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v1.0.0-plugin-test",
	})
	rel := e2eutil.ToolObject(t, relRaw)
	releaseID := e2eutil.StringField(t, rel, "id")

	// Create a complex task (triggers design-coverage gate).
	complexRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Migrate user data to new schema",
	})
	complexTask := e2eutil.ToolObject(t, complexRaw)
	complexTaskID := e2eutil.StringField(t, complexTask, "id")

	s.CallTool("tasks", map[string]any{
		"action":              "update",
		"id":                  complexTaskID,
		"priority":            "high",
		"description":         "Migrate all user data from v1 to v2 format",
		"acceptance_criteria": "All data migrated without loss",
	})

	// Create a simple task (should not trigger design-coverage gate).
	s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Fix typo in docs",
	})

	// Run plan review via releases tool.
	reviewRaw := s.CallTool("releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	})
	resp := e2eutil.ToolObject(t, reviewRaw)

	// Source should be "local" (Mode 1).
	if resp["source"] != "local" {
		t.Errorf("source = %v, want local", resp["source"])
	}

	if resp["review_scope"] != "structural" || resp["content_evaluated"] != false {
		t.Errorf("expected a structural plan review: %v", resp)
	}
	if checks, ok := resp["checks_run"].([]any); !ok || len(checks) == 0 {
		t.Errorf("missing plan review checks: %v", resp)
	}
	if _, ok := resp["score"]; ok {
		t.Error("public plan review contains score")
	}

	// Findings should be present.
	findings, ok := resp["findings"].([]any)
	if !ok {
		t.Fatalf("findings should be an array, got: %T", resp["findings"])
	}

	// There should be at least one finding (the complex task should trigger gates).
	if len(findings) == 0 {
		t.Error("expected at least one finding from plan review gates")
	}
}

// TestDefaultPlugin_FullTaskLifecycle exercises the complete task lifecycle
// (create -> claim -> design -> local review -> implement -> complete) in a
// single MCP session, verifying that the plugin system is active throughout.
func TestDefaultPlugin_FullTaskLifecycle(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Step 1: Verify the plugin is active by checking tools/list works
	// (the plugin system initializes during MCP startup).
	resp := s.Send("tools/list", map[string]any{})
	var toolsList struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &toolsList); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	// Core tools should be available (they're registered alongside plugin init).
	foundDesigns := false
	foundReleases := false
	for _, tool := range toolsList.Tools {
		if tool.Name == "designs" {
			foundDesigns = true
		}
		if tool.Name == "releases" {
			foundReleases = true
		}
	}
	if !foundDesigns {
		t.Error("tools/list should include 'designs'")
	}
	if !foundReleases {
		t.Error("tools/list should include 'releases'")
	}

	// Step 2: Create project and task.
	_, taskID := mcpCreateProjectAndTask(t, s, "Plugin Lifecycle Full Test")

	// Step 3: Claim the task.
	claimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "plugin-test-agent",
	})
	claimResult := e2eutil.ParseToolResult(t, claimRaw)
	if claimResult.IsError {
		t.Fatalf("claim failed: %s", claimResult.Content[0].Text)
	}
	claimed := e2eutil.ToolObject(t, claimRaw)
	if claimed["status"] != "claimed" {
		t.Errorf("after claim, status = %v, want claimed", claimed["status"])
	}

	// Step 4: Store a design.
	designRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID}, authorshipDesignContent))
	designResult := e2eutil.ParseToolResult(t, designRaw)
	if designResult.IsError {
		t.Fatalf("create design failed: %s", designResult.Content[0].Text)
	}

	// Step 5: Run local design review (through plugin gates).
	reviewRaw := s.CallTool("designs", map[string]any{
		"action":  "review",
		"task_id": taskID,
	})

	// Verify review produced a status.
	reviewResp := e2eutil.ToolObject(t, reviewRaw)
	reviewStatus, _ := reviewResp["status"].(string)
	if reviewStatus == "" {
		t.Fatal("design review should return a status")
	}

	// Structural completion is not implementation approval.
	if v, ok := reviewResp["status_transition"]; !ok || v != nil {
		t.Fatalf("expected null transition: %#v", reviewResp)
	}
	after := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "get", "id": taskID}))
	if after["status"] != "design_ready" {
		t.Fatalf("review changed task status: %#v", after)
	}
	refused := e2eutil.ParseToolResult(t, s.CallTool("tasks", map[string]any{"action": "update", "id": taskID, "status": "in_progress"}))
	if !refused.IsError {
		t.Fatal("structural review admitted implementation")
	}
	attestE2EDesign(t, s, taskID, reviewResp)

	// Step 6: Claim the approved designed task.

	implClaimRaw := s.CallTool("tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "plugin-test-agent",
	})
	implClaimResult := e2eutil.ParseToolResult(t, implClaimRaw)
	if implClaimResult.IsError {
		t.Fatalf("implementation claim failed: %s", implClaimResult.Content[0].Text)
	}
	implClaimed := e2eutil.ToolObject(t, implClaimRaw)
	if implClaimed["status"] != "claimed" {
		t.Errorf("after implementation claim, status = %v, want claimed", implClaimed["status"])
	}

	e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "update", "id": taskID, "status": "in_progress", "agent_id": "plugin-test-agent"}))

	// Step 7: Log progress.
	progRaw := s.CallTool("tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    taskID,
		"agent_id":   "plugin-test-agent",
		"percentage": 50,
		"notes":      "implementation in progress",
	})
	progResult := e2eutil.ParseToolResult(t, progRaw)
	if progResult.IsError {
		t.Fatalf("log_progress failed: %s", progResult.Content[0].Text)
	}

	// Step 8: Log progress at 100%.
	prog100Raw := s.CallTool("tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    taskID,
		"agent_id":   "plugin-test-agent",
		"percentage": 100,
		"notes":      "implementation complete",
	})
	prog100Result := e2eutil.ParseToolResult(t, prog100Raw)
	if prog100Result.IsError {
		t.Fatalf("log_progress 100%% failed: %s", prog100Result.Content[0].Text)
	}

	// Step 9: Complete the task.
	completeRaw := s.CallTool("tasks", map[string]any{
		"action":   "complete",
		"task_id":  taskID,
		"agent_id": "plugin-test-agent",
		"summary":  "Feature implemented with plugin gates active",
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

	// Step 9: Verify the task is complete via get.
	fetched := mcpGetTask(t, s, taskID)
	if fetched["status"] != "completed" {
		t.Errorf("fetched status = %v, want completed", fetched["status"])
	}

	// Step 10: Verify work logs capture the full lifecycle.
	logsRaw := s.CallTool("tasks", map[string]any{
		"action":  "list_work_logs",
		"task_id": taskID,
	})
	logsResult := e2eutil.ParseToolResult(t, logsRaw)
	if logsResult.IsError {
		t.Fatalf("list_work_logs failed: %s", logsResult.Content[0].Text)
	}
	logs := e2eutil.ToolArray(t, logsRaw)

	// Expect at least 4 entries: claim, progress(50), progress(100), complete.
	if len(logs) < 4 {
		t.Errorf("expected at least 4 work log entries, got %d", len(logs))
	}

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
