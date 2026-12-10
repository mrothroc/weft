package runtime

import (
	"fmt"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestPlanReviewDesignCoverageE2E exercises the full MCP stack (binary + JSON-RPC)
// to verify that the DesignCoverageGate produces findings for complex tasks and
// not for simple tasks, and that the plan score reflects the design coverage dimension.
func TestPlanReviewDesignCoverageE2E(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// --- Setup: create project and release ---

	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Design Coverage E2E",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, proj, "id")

	relRaw := s.CallTool("releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v1.0.0",
	})
	rel := e2eutil.ToolObject(t, relRaw)
	releaseID := e2eutil.StringField(t, rel, "id")

	// --- Create the complex task: high priority, complexity keyword ("migrate"),
	// description containing "migrate", and will have 4 dependents. ---

	complexTaskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Migrate database schema to v2",
	})
	complexTask := e2eutil.ToolObject(t, complexTaskRaw)
	complexTaskID := e2eutil.StringField(t, complexTask, "id")

	// Update with high priority, description, and AC.
	s.CallTool("tasks", map[string]any{
		"action":              "update",
		"id":                  complexTaskID,
		"priority":            "high",
		"description":         "Migrate the entire database schema from v1 to v2 format",
		"acceptance_criteria": "All data migrated without loss; rollback tested",
	})

	// Create a second complex task: critical priority, complexity keyword ("refactor").
	complexTask2Raw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Refactor authentication module",
	})
	complexTask2 := e2eutil.ToolObject(t, complexTask2Raw)
	complexTask2ID := e2eutil.StringField(t, complexTask2, "id")

	s.CallTool("tasks", map[string]any{
		"action":              "update",
		"id":                  complexTask2ID,
		"priority":            "critical",
		"description":         "Refactor auth module for better testability",
		"acceptance_criteria": "All auth tests pass; no regression",
	})

	// --- Create simple tasks: low priority, no complexity keywords, descriptions present. ---

	simpleTask1Raw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Update README with new badges",
	})
	simpleTask1 := e2eutil.ToolObject(t, simpleTask1Raw)
	simpleTask1ID := e2eutil.StringField(t, simpleTask1, "id")

	s.CallTool("tasks", map[string]any{
		"action":              "update",
		"id":                  simpleTask1ID,
		"priority":            "low",
		"description":         "Add CI badge and coverage badge to README",
		"acceptance_criteria": "Badges render correctly on GitHub",
	})

	simpleTask2Raw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Fix typo in error message",
	})
	simpleTask2 := e2eutil.ToolObject(t, simpleTask2Raw)
	simpleTask2ID := e2eutil.StringField(t, simpleTask2, "id")

	s.CallTool("tasks", map[string]any{
		"action":              "update",
		"id":                  simpleTask2ID,
		"priority":            "low",
		"description":         "Correct spelling in user-facing error message",
		"acceptance_criteria": "Error message displays correctly",
	})

	// --- Create 4 dependent tasks that depend on the complex task (threshold is 3). ---
	// This triggers the high-dependency-count check.
	// Also include a "skeleton" keyword in the first task to satisfy the sequencing gate.

	for i := 0; i < 4; i++ {
		title := fmt.Sprintf("Dependent feature %d", i+1)
		if i == 0 {
			title = "Build skeleton for dependent feature 1"
		}
		depRaw := s.CallTool("tasks", map[string]any{
			"action":     "create",
			"project_id": projectID,
			"release_id": releaseID,
			"name":       title,
		})
		depTask := e2eutil.ToolObject(t, depRaw)
		depTaskID := e2eutil.StringField(t, depTask, "id")

		s.CallTool("tasks", map[string]any{
			"action":              "update",
			"id":                  depTaskID,
			"description":         fmt.Sprintf("Feature %d depends on schema migration", i+1),
			"acceptance_criteria": fmt.Sprintf("Feature %d works with new schema", i+1),
		})

		// Add dependency: dependent task depends on complex task.
		s.CallTool("tasks", map[string]any{
			"action":             "add_dep",
			"task_id":            depTaskID,
			"depends_on_task_id": complexTaskID,
		})
	}

	// --- Run plan review via releases tool ---

	reviewRaw := s.CallTool("releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	})
	resp := e2eutil.ToolObject(t, reviewRaw)

	// --- Assertions ---

	// 1. Source should be "local" (Mode 1, no cloud).
	if resp["source"] != "local" {
		t.Errorf("source = %v, want local", resp["source"])
	}

	// 2. The local plan review is structural: no content score, and it names
	// the rule checks it ran.
	if v, ok := resp["score"]; ok {
		t.Errorf("structural plan review carries score=%v, want no score", v)
	}
	if resp["review_scope"] != "structural" || resp["content_evaluated"] != false {
		t.Errorf("review_scope=%v content_evaluated=%v, want structural/false", resp["review_scope"], resp["content_evaluated"])
	}
	if checks, ok := resp["checks_run"].([]any); !ok || len(checks) == 0 {
		t.Fatalf("checks_run should be a non-empty array, got: %T (%v)", resp["checks_run"], resp["checks_run"])
	}

	// 3. Findings should be present.
	findings, ok := resp["findings"].([]any)
	if !ok {
		t.Fatalf("findings should be an array, got: %T", resp["findings"])
	}

	// 4. Design Coverage findings should exist.
	var designCoverageFindings []map[string]any
	for _, f := range findings {
		finding, ok := f.(map[string]any)
		if !ok {
			t.Fatalf("findings item is not an object (got %T) in response: %v", f, resp)
		}
		if finding["category"] == "Design Coverage" {
			designCoverageFindings = append(designCoverageFindings, finding)
		}
	}

	if len(designCoverageFindings) == 0 {
		t.Fatalf("expected Design Coverage findings, got none; all findings: %v", findings)
	}

	// 5. Design Coverage findings should reference complex task titles, not simple ones.
	complexTaskTitle := "Migrate database schema to v2"
	complexTask2Title := "Refactor authentication module"
	simpleTask1Title := "Update README with new badges"
	simpleTask2Title := "Fix typo in error message"

	foundComplexRef := false
	for _, f := range designCoverageFindings {
		msg := e2eutil.StringField(t, f, "message")

		// Check that at least one finding references a complex task.
		if strings.Contains(msg, complexTaskTitle) || strings.Contains(msg, complexTask2Title) {
			foundComplexRef = true
		}

		// Check that no finding references a simple task.
		if strings.Contains(msg, simpleTask1Title) {
			t.Errorf("Design Coverage finding should NOT reference simple task %q, but found: %s",
				simpleTask1Title, msg)
		}
		if strings.Contains(msg, simpleTask2Title) {
			t.Errorf("Design Coverage finding should NOT reference simple task %q, but found: %s",
				simpleTask2Title, msg)
		}
	}

	if !foundComplexRef {
		t.Errorf("expected at least one Design Coverage finding referencing complex tasks (%q or %q), got findings: %v",
			complexTaskTitle, complexTask2Title, designCoverageFindings)
	}

	// 6. Verify specific gate trigger:
	//    - High dependency count (complex task has 4 dependents >= threshold of 3)
	foundHighDepCount := false

	for _, f := range designCoverageFindings {
		msg := e2eutil.StringField(t, f, "message")
		if strings.Contains(msg, "dependents") {
			foundHighDepCount = true
		}
	}

	if !foundHighDepCount {
		t.Errorf("expected a Design Coverage finding for high dependency count (4 dependents); findings: %v", designCoverageFindings)
	}

	// 7. Suppress unused variable warnings for simple task IDs (used for clarity above).
	_ = simpleTask1ID
	_ = simpleTask2ID
}
