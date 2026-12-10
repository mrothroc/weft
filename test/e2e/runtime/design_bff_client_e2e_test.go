package runtime

import (
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestE2E_DesignBFFClient exercises the full design workflow — create a design,
// retrieve it by task ID, and submit it for review — through the host's real
// client<->plugin contract: the MCP tool envelope carried over the stdio
// transport to the weft-local plugin subprocess.
//
// Reconciliation of the originating task's acceptance criteria: the host repo
// has no `pkg/bff` package and no generated BFF client. The cloud "design
// review through a BFF HTTP endpoint" path was removed from the core binary and
// re-delivered via a review plugin (see the t.Skip-guarded TestE2E_ReviewPipeline
// / TestDesignReviewE2E_* functions, which only ever asserted
// design_document != nil). The surviving, host-applicable contract boundary the
// design payload crosses is this JSON-RPC tool envelope. This test asserts the
// host-applicable form of "design_document as object": the design entity
// round-trips by task ID with content intact, and the review result travels as a
// structured JSON object (findings is a JSON array, score is absent, status is a
// valid disposition) rather than a stringified blob.
func TestE2E_DesignBFFClient(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "Design BFF Client E2E", "Design workflow through client contract")

	e2eutil.ToolObject(t, s.CallTool("tasks", map[string]any{"action": "update", "id": taskID, "status": "needs_design"}))

	// Step 1: create the design. The create response must be a structured JSON
	// object (not a string/array) carrying typed fields, with content preserved
	// verbatim across the client<->plugin boundary.
	createRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": "e2e-bff-client-design-author"}, authorshipDesignContent))
	created := e2eutil.ToolObject(t, createRaw)
	createdID := e2eutil.StringField(t, created, "id")
	if createdID == "" {
		t.Fatal("create response should carry a non-empty design id")
	}
	if created["task_id"] != taskID {
		t.Errorf("create task_id = %v, want %v", created["task_id"], taskID)
	}
	if created["content"] != testfixture.CanonicalDesign(authorshipDesignContent) {
		t.Errorf("create content did not round-trip; got %v", created["content"])
	}
	if created["status"] != "draft" {
		t.Errorf("create status = %v, want draft", created["status"])
	}

	// Step 2: retrieve by task ID and assert the design_document round-trips as
	// structured data — same id, same content byte-for-byte.
	getRaw := s.CallTool("designs", map[string]any{
		"action":  "get_by_task",
		"task_id": taskID,
	})
	fetched := e2eutil.ToolObject(t, getRaw)
	if fetched["id"] != createdID {
		t.Errorf("get_by_task id = %v, want %v", fetched["id"], createdID)
	}
	if fetched["task_id"] != taskID {
		t.Errorf("get_by_task task_id = %v, want %v", fetched["task_id"], taskID)
	}
	if fetched["content"] != testfixture.CanonicalDesign(authorshipDesignContent) {
		t.Errorf("get_by_task content did not round-trip; got %v", fetched["content"])
	}

	// Step 3: submit for review through the same client<->plugin contract and
	// assert the review result is a structured object on the wire.
	reviewRaw := s.CallTool("designs", map[string]any{
		"action":  "review",
		"task_id": taskID,
	})

	// Decode the raw tool-result text explicitly so the object-shape guard runs
	// against the wire bytes, not a pre-shaped helper. This catches a regression
	// that stringifies a structured field (the host-applicable form of the AC's
	// "design_document as object" assertion).
	reviewResult := e2eutil.ParseToolResult(t, reviewRaw)
	if reviewResult.IsError {
		if len(reviewResult.Content) > 0 {
			t.Fatalf("review returned an error: %s", reviewResult.Content[0].Text)
		}
		t.Fatal("review returned an error with no content")
	}
	if len(reviewResult.Content) == 0 {
		t.Fatal("review result has no content")
	}
	var review map[string]any
	if err := json.Unmarshal([]byte(reviewResult.Content[0].Text), &review); err != nil {
		t.Fatalf("review result is not a JSON object: %v\npayload: %s", err, reviewResult.Content[0].Text)
	}

	if review["task_id"] != taskID {
		t.Errorf("review task_id = %v, want %v", review["task_id"], taskID)
	}
	if review["source"] != "local" {
		t.Errorf("review source = %v, want local", review["source"])
	}

	status := e2eutil.StringField(t, review, "status")
	validStatuses := map[string]bool{"structural_precondition_passed": true, "needs_revision": true, "unable_to_evaluate": true}
	if !validStatuses[status] {
		t.Errorf("review status = %q, want one of structural_precondition_passed/needs_revision/unable_to_evaluate", status)
	}

	if _, ok := review["score"]; ok {
		t.Fatal("structural review returned content score")
	}
	if v, ok := review["status_transition"]; !ok || v != nil {
		t.Fatalf("expected explicit null transition: %#v", review)
	}
	if review["review_scope"] != "structural" || review["content_evaluated"] != false || review["approval_required"] != true {
		t.Fatalf("wrong structural contract: %#v", review)
	}
	// Design review runs the structural, security-heuristic and project
	// decision (KB constraint) rules, in that order.
	wantChecks := []any{"StructuralGate", "SecurityHeuristicGate", "KBConstraintGate"}
	if checks, ok := review["checks_run"].([]any); !ok || !reflect.DeepEqual(checks, wantChecks) {
		t.Fatalf("checks_run = %#v, want %#v", review["checks_run"], wantChecks)
	}

	// Object-shape guard: findings must be a JSON array, not a stringified blob.
	if _, ok := review["findings"].([]any); !ok {
		t.Errorf("review findings is not a JSON array (got %T): %v", review["findings"], review["findings"])
	}
	attestE2EDesign(t, s, taskID, review)

}
