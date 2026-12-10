package runtime

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestDesignAttestationE2E uses the real host MCP server and its staged local
// plugin. Rebuild the staged plugin before executing this test; vet only
// compiles its contract and cannot establish runtime success or measured cost.
func TestDesignAttestationE2E(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "sdlc.db")
	s := e2eutil.StartMCPWithEnv(t, db, root)
	project := e2eutil.ToolObject(t, s.CallTool("projects", map[string]any{"action": "create", "name": "Attested review"}))
	const author = "design-author"
	const reviewer = "independent-reviewer"
	for _, kind := range []string{"agent", "human"} {
		t.Run(kind, func(t *testing.T) {
			task := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "create", "project_id": project["id"], "name": "Independently reviewed design", "needs_design": true}))
			taskID := e2eutil.StringField(t, task, "id")
			claimed := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "claim", "task_id": taskID, "agent_id": author}))
			if claimed["status"] != "claimed" {
				t.Fatalf("design claim failed: %+v", claimed)
			}
			design := e2eutil.ToolObject(t, s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "store", "task_id": taskID}, authorshipDesignContent)))
			if design["author"] != author || design["status"] != "draft" {
				t.Fatalf("design authorship missing: %+v", design)
			}
			assertGuidanceNamesAttest(t, "designs store", design)
			before := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "get", "task_id": taskID}))
			beforeHistory := e2eutil.ToolText(t, s.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": taskID}))
			review := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "review", "task_id": taskID}))
			if review["status"] != "structural_precondition_passed" || review["disposition"] != "STRUCTURAL_PRECONDITION_PASSED" || review["status_transition"] != nil || review["design_revision"] == nil {
				t.Fatalf("structural contract: %+v", review)
			}
			if _, present := review["score"]; present {
				t.Fatal("structural review exposed content score")
			}
			assertGuidanceNamesAttest(t, "designs review", review)
			after := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "get", "task_id": taskID}))
			if after["status"] != before["status"] || after["updated_at"] != before["updated_at"] || after["status"] == "ready_for_implementation" {
				t.Fatalf("structural review moved task: before=%+v after=%+v", before, after)
			}
			if history := e2eutil.ToolText(t, s.CallTool("tasks", map[string]any{"action": "list_status_history", "task_id": taskID})); history != beforeHistory {
				t.Fatal("structural review changed history")
			}
			request := map[string]any{"action": "attest", "task_id": taskID, "structural_review_id": review["structural_review_id"], "reviewer_id": author, "reviewer_kind": kind, "verdict": "APPROVED"}
			refused := e2eutil.ParseToolResult(t, s.CallTool("designs", request))
			if !refused.IsError || len(refused.Content) == 0 || !strings.Contains(refused.Content[0].Text, "reviewer_not_design_author") {
				t.Fatalf("self attestation accepted: %+v", refused)
			}
			request["reviewer_id"] = reviewer
			approved := e2eutil.ToolObject(t, s.CallTool("designs", request))
			approvedTask, ok := approved["task"].(map[string]any)
			if !ok || approvedTask["status"] != "ready_for_implementation" || approvedTask["claimed_by"] != author {
				t.Fatalf("attestation lost readiness/claim: %+v", approved)
			}
			attestation, ok := approved["attestation"].(map[string]any)
			if !ok || attestation["reviewer_id"] != reviewer || attestation["reviewer_kind"] != kind || attestation["structural_review_id"] != review["structural_review_id"] {
				t.Fatalf("attestation lost evidence: %+v", approved)
			}
			for _, action := range []string{"status", "get_by_task"} {
				read := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": action, "task_id": taskID}))
				saved, ok := read["attestation"].(map[string]any)
				if !ok || saved["id"] != attestation["id"] || read["approval_source"] != "design_review_attestation" || read["approval_valid"] != true || read["structural_review"] == nil {
					t.Fatalf("public persisted readback lost: %+v", read)
				}
				revisionJSON, err := json.Marshal(saved["approval_revision"])
				if err != nil {
					t.Fatal(err)
				}
				reviewedJSON, err := json.Marshal(review["design_revision"])
				if err != nil {
					t.Fatal(err)
				}
				if string(revisionJSON) != string(reviewedJSON) {
					t.Fatalf("reviewed revision changed: %s / %s", revisionJSON, reviewedJSON)
				}
			}
			// The task record itself, read independently of the attest response.
			readTask := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "get", "task_id": taskID}))
			if readTask["id"] != taskID || readTask["status"] != "ready_for_implementation" {
				t.Fatalf("task read back is not ready_for_implementation: %+v", readTask)
			}
			reclaimed := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "claim", "task_id": taskID, "agent_id": author}))
			if reclaimed["status"] != "claimed" {
				t.Fatalf("implementation claim failed: %+v", reclaimed)
			}
			started := e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "update", "task_id": taskID, "status": "in_progress", "agent_id": author}))
			if started["status"] != "in_progress" || started["claimed_by"] != author {
				t.Fatalf("attested implementation refused: %+v", started)
			}
		})
	}
	stdout, stderr, err := e2eutil.RunCLIInDir(t, db, root, "designs", "attest", "--help")
	if err != nil {
		t.Fatalf("attest help failed: %v / %s", err, stderr)
	}
	for _, flag := range []string{"--task-id", "--structural-review-id", "--reviewer-id", "--reviewer-kind", "--verdict", "--findings-file"} {
		if !strings.Contains(stdout, flag) {
			t.Fatalf("served CLI help missing %s: %s", flag, stdout)
		}
	}
}

// assertGuidanceNamesAttest asserts the runtime guidance returned with a
// response sends the orchestrator to the judged review. weft-local's bundled
// review is a structural precondition that never approves, so guidance that
// stopped at "submit it for review" would leave the reader at a command that
// cannot grant approval. The required attest step must leave the verdict a
// placeholder; pre-filling verdict=APPROVED would nudge a rubber stamp.
func assertGuidanceNamesAttest(t *testing.T, label string, response map[string]any) {
	t.Helper()
	pg, ok := response["pattern_guidance"].(map[string]any)
	if !ok {
		t.Fatalf("%s response has no pattern_guidance object: %#v", label, response)
	}
	required, ok := pg["required_actions"].([]any)
	if !ok {
		t.Fatalf("%s guidance required_actions is not an array: %#v", label, pg)
	}
	foundAttest := false
	for _, raw := range required {
		step, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		cmd, _ := step["command"].(string)
		if strings.HasPrefix(cmd, "designs action=attest") {
			foundAttest = true
			if !strings.Contains(cmd, "verdict=<APPROVED|NEEDS_REVISION>") {
				t.Errorf("%s attest step must leave the verdict a placeholder: %s", label, cmd)
			}
		}
	}
	if !foundAttest {
		t.Fatalf("%s guidance requires no designs attest step: %#v", label, required)
	}
	guidance, _ := pg["guidance"].(string)
	for _, want := range []string{"structural", "status_transition", "null", "never approve", "independent", "author", "claimant", "structural_review_id"} {
		if !strings.Contains(guidance, want) {
			t.Fatalf("%s guidance missing %q: %s", label, want, guidance)
		}
	}
}

func attestE2EDesign(t *testing.T, s *e2eutil.MCPSession, taskID string, review map[string]any) map[string]any {
	t.Helper()
	out := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "attest", "task_id": taskID, "structural_review_id": review["structural_review_id"], "reviewer_id": "independent-e2e-reviewer", "reviewer_kind": "human", "verdict": "APPROVED"}))
	task, ok := out["task"].(map[string]any)
	if !ok || task["status"] != "ready_for_implementation" {
		t.Fatalf("attestation readiness missing: %+v", out)
	}
	read := e2eutil.ToolObject(t, s.CallTool("designs", map[string]any{"action": "get_by_task", "task_id": taskID}))
	if read["approval_valid"] != true || read["approval_source"] != "design_review_attestation" {
		t.Fatalf("attestation permission missing: %+v", read)
	}
	return out
}
