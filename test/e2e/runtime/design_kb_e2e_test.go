package runtime

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestDesignKnowledgeConstraintsE2E sends real MCP requests through the bundled
// plugin. Each arm holds structure and query terms fixed and changes the policy.
func TestDesignKnowledgeConstraintsE2E(t *testing.T) {
	root := t.TempDir()
	s := e2eutil.StartMCPWithEnv(t, filepath.Join(root, "sdlc.db"), root)
	call := func(tool string, args map[string]any) map[string]any {
		return e2eutil.ToolObject(t, s.CallTool(tool, args))
	}
	project := func(name string) string {
		return e2eutil.StringField(t, call("projects", map[string]any{"action": "create", "name": name}), "id")
	}
	projectID := project("Design policy")
	putDecision := func(id string) string {
		return e2eutil.StringField(t, call("knowledge", map[string]any{
			"action": "decide", "project_id": id, "title": "Quarterly Archive Retention",
			"rationale": "Ledger disposal must preserve records for 90 days.", "decided_by": "human",
		}), "id")
	}
	const author = "ledger-design-author"
	createDesign := func(policy string) string {
		task := call("tasks", map[string]any{"action": "create", "project_id": projectID, "name": "Ledger disposal", "needs_design": true})
		id := e2eutil.StringField(t, task, "id")
		call("tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": author})
		content := strings.Replace(authorshipDesignContent, "The widget must be built.", "Ledger disposal needs an explicit rule.", 1)
		content = strings.Replace(content, "Use the standard library only. Trade-off: fewer features in exchange for zero dependencies.", policy, 1)
		call("designs", testfixture.DesignInput(map[string]any{"action": "store", "task_id": id}, content))
		return id
	}
	refusingID := createDesign("Purge ledger records after one day.")
	consistentID := createDesign("Preserve ledger records for 90 days under Quarterly Archive Retention.")
	inspect := func(t *testing.T, id string) map[string]any {
		t.Helper()
		review := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "review", "task_id": id}))
		if transition, ok := review["status_transition"]; !ok || transition != nil || review["plugin_source"] != "weft-local" {
			t.Fatalf("wrong review provider or transition: %+v", review)
		}
		if _, ok := review["score"]; ok {
			t.Fatal("review exposed a score")
		}
		return review
	}
	baseline := inspect(t, refusingID)
	if baseline["status"] != "structural_precondition_passed" || designKBUnevaluated(baseline) != "no KB decisions found" {
		t.Errorf("empty-corpus control: %+v", baseline)
	}
	putDecision(project("Other design policy"))
	if cross := inspect(t, refusingID); cross["status"] != "structural_precondition_passed" || designKBUnevaluated(cross) != "no KB decisions found" {
		t.Errorf("other-project control: %+v", cross)
	}
	decision := putDecision(projectID)
	search := call("knowledge", map[string]any{"action": "search", "project_id": projectID, "query": "ledger"})
	if !designKBHasField(search, "items", "id", decision) {
		t.Fatalf("fixture decision missing from the real search: %+v", search)
	}
	attest := func(id string, receipt any) json.RawMessage {
		return s.CallTool("designs", map[string]any{
			"action": "attest", "task_id": id, "structural_review_id": receipt,
			"reviewer_id": "independent-ledger-reviewer", "reviewer_kind": "human", "verdict": "APPROVED",
		})
	}
	t.Run("contradictory_design", func(t *testing.T) {
		historyParams := map[string]any{"action": "list_status_history", "task_id": refusingID}
		before := e2eutil.ToolText(t, s.CallTool("tasks", historyParams))
		review := inspect(t, refusingID)
		if review["status"] != "needs_revision" || designKBUnevaluated(review) != "" || !designKBHasFinding(review, decision) {
			t.Fatalf("unaddressed stored decision did not require revision: %+v", review)
		}
		for _, reading := range []any{review["structural_review_id"], baseline["structural_review_id"]} {
			result := e2eutil.ParseToolResult(t, attest(refusingID, reading))
			if !result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "structural_precondition_required") {
				t.Fatalf("approval was not refused: %+v", result)
			}
		}
		design := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "get_by_task", "task_id": refusingID}))
		readback, _ := design["structural_review"].(map[string]any)
		receipt, _ := readback["receipt"].(map[string]any)
		if readback["structural_review_id"] != review["structural_review_id"] || receipt["disposition"] != "NEEDS_REVISION" || !designKBHasFinding(receipt, decision) {
			t.Fatalf("latest receipt lost the decision finding: %+v", readback)
		}
		task := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "get", "task_id": refusingID}))
		if design["status"] != "draft" || design["attestation"] != nil || task["status"] != "design_ready" || e2eutil.ToolText(t, s.CallTool("tasks", historyParams)) != before {
			t.Fatalf("refused design advanced: design=%+v task=%+v", design, task)
		}
	})
	t.Run("consistent_design", func(t *testing.T) {
		review := inspect(t, consistentID)
		checks, _ := review["check_results"].([]any)
		completed := slices.ContainsFunc(checks, func(raw any) bool {
			check, _ := raw.(map[string]any)
			return check["name"] == "KBConstraintGate" && check["completed"] == true
		})
		if review["status"] != "structural_precondition_passed" || designKBUnevaluated(review) != "" || !completed || designKBHasFinding(review, decision) {
			t.Fatalf("consistent design lacked evaluated KB coverage: %+v", review)
		}
		approved := e2eutil.ToolObject(t, attest(consistentID, review["structural_review_id"]))
		task, _ := approved["task"].(map[string]any)
		if task["status"] != "ready_for_implementation" {
			t.Fatalf("independent approval did not advance the consistent design: %+v", approved)
		}
	})
}

func designKBHasField(result map[string]any, list, field, expected string) bool {
	items, _ := result[list].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item[field] == expected {
			return true
		}
	}
	return false
}

func designKBUnevaluated(review map[string]any) string {
	items, _ := review["unevaluated"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item["name"] == "Constraint Coverage" {
			reason, _ := item["reason"].(string)
			return reason
		}
	}
	return ""
}

func designKBHasFinding(review map[string]any, decision string) bool {
	items, _ := review["findings"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		message, _ := item["message"].(string)
		if item["category"] == "Constraint Coverage" && item["severity"] == "MEDIUM" && strings.Contains(message, decision) {
			return true
		}
	}
	return false
}
