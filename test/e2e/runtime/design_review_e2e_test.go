package runtime

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// TestDesignReviewE2E_MCPFullPipeline tests the full design review pipeline via MCP:
// create project -> create task -> create design -> auth (via token) -> designs review.
// This validates request construction, BFF routing, response parsing, and verdict extraction.
func TestDesignReviewE2E_MCPFullPipeline(t *testing.T) {
	t.Skip("cloud design review is now delivered via a review plugin; this test exercises removed cloud/review code paths")
	var mu sync.Mutex
	var receivedReq map[string]any
	var receivedAuth string
	var receivedPath string

	// Mock BFF design review endpoint.
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		receivedAuth = r.Header.Get("Authorization")
		receivedPath = r.URL.Path

		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		receivedReq = body

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "needs_revision",
			"findings": []map[string]any{
				{
					"severity":       "critical",
					"category":       "security",
					"message":        "Missing input validation in OAuth handler",
					"recommendation": "Add validation for all redirect URIs",
				},
				{
					"severity":       "warning",
					"category":       "performance",
					"message":        "Token refresh has no caching",
					"recommendation": "Add short-lived cache for refresh tokens",
				},
			},
		})
	}))
	defer mockBFF.Close()

	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}

	token := e2eutil.MakeE2EJWT(t, "designreview@example.com", time.Now().Add(time.Hour))

	// Start MCP with BFF URL pointing at mock, and pre-auth token.
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	// Step 1: Verify auth status shows logged in.
	statusRaw := s.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["logged_in"] != true {
		t.Fatalf("expected logged_in=true, got: %v", status["logged_in"])
	}

	// Step 2: Create project.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Design Review E2E Project",
	})
	project := e2eutil.ToolObject(t, projRaw)
	projectID := e2eutil.StringField(t, project, "id")

	// Step 3: Create task.
	taskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"name":       "Implement OAuth refresh",
		"project_id": projectID,
	})
	task := e2eutil.ToolObject(t, taskRaw)
	taskID := e2eutil.StringField(t, task, "id")

	// Step 4: Create design.
	designRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID}, e2eutil.ValidDesignContent))
	designResult := e2eutil.ParseToolResult(t, designRaw)
	if designResult.IsError {
		t.Fatalf("create design failed: %s", designResult.Content[0].Text)
	}

	// Step 5: Submit design for review.
	reviewRaw := s.CallTool("designs", map[string]any{
		"action":       "review",
		"task_id":      taskID,
		"project_name": "Design Review E2E Project",
	})
	resp := e2eutil.ToolObject(t, reviewRaw)

	// Verify status.
	if resp["status"] != "needs_revision" {
		t.Errorf("review status = %v, want needs_revision", resp["status"])
	}

	// Verify findings.
	findings, ok := resp["findings"].([]any)
	if !ok {
		t.Fatalf("findings should be an array, got: %T", resp["findings"])
	}
	if len(findings) != 2 {
		t.Fatalf("findings count = %d, want 2", len(findings))
	}

	// Verify first finding details.
	f0, ok := findings[0].(map[string]any)
	if !ok {
		t.Fatalf("findings[0] is not an object (got %T) in response: %v", findings[0], resp)
	}
	if f0["severity"] != "critical" {
		t.Errorf("finding[0].severity = %v, want critical", f0["severity"])
	}
	if f0["category"] != "security" {
		t.Errorf("finding[0].category = %v, want security", f0["category"])
	}
	if !strings.Contains(e2eutil.StringField(t, f0, "message"), "Missing input validation") {
		t.Errorf("finding[0].message should mention input validation, got: %v", f0["message"])
	}

	// Verify summary.
	if resp["summary"] == nil {
		t.Error("response should contain summary")
	}
	summary := e2eutil.StringField(t, resp, "summary")
	if !strings.Contains(summary, "1 critical") {
		t.Errorf("summary should mention 1 critical, got: %s", summary)
	}

	// Step 7: Verify BFF received correct request.
	mu.Lock()
	defer mu.Unlock()

	if receivedPath != "/api/v1/reviews/design" {
		t.Errorf("BFF path = %q, want /api/v1/reviews/design", receivedPath)
	}
	if receivedAuth == "" {
		t.Error("BFF should have received Authorization header")
	}
	if !strings.HasPrefix(receivedAuth, "Bearer ") {
		t.Errorf("Authorization should be Bearer token, got: %s", receivedAuth)
	}

	// Verify request body.
	if receivedReq == nil {
		t.Fatal("BFF should have received a request body")
	}
	if receivedReq["task_id"] != taskID {
		t.Errorf("request task_id = %v, want %s", receivedReq["task_id"], taskID)
	}
	if receivedReq["design_document"] == nil {
		t.Error("request should contain design_document")
	}
	if receivedReq["project_context"] == nil {
		t.Error("request should contain project_context")
	}
	pc, ok := receivedReq["project_context"].(map[string]any)
	if ok && pc["project_name"] != "Design Review E2E Project" {
		t.Errorf("project_name = %v, want Design Review E2E Project", pc["project_name"])
	}
}

// TestDesignReviewE2E_MCPApproved tests a successful review with "approved" status.
func TestDesignReviewE2E_MCPApproved(t *testing.T) {
	t.Skip("cloud design review is now delivered via a review plugin; this test exercises removed cloud/review code paths")
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "approved",
			"findings": []any{},
		})
	}))
	defer mockBFF.Close()

	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	token := e2eutil.MakeE2EJWT(t, "approved@example.com", time.Now().Add(time.Hour))

	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	// Create project -> task -> design.
	projRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Approved Design Project",
	})
	proj := e2eutil.ToolObject(t, projRaw)
	projID := e2eutil.StringField(t, proj, "id")

	taskRaw := s.CallTool("tasks", map[string]any{
		"action":     "create",
		"name":       "Good design task",
		"project_id": projID,
	})
	tsk := e2eutil.ToolObject(t, taskRaw)
	taskID := e2eutil.StringField(t, tsk, "id")

	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID}, e2eutil.ValidDesignContent))

	// Review.
	raw := s.CallTool("designs", map[string]any{
		"action":  "review",
		"task_id": taskID,
	})
	resp := e2eutil.ToolObject(t, raw)

	if resp["status"] != "approved" {
		t.Errorf("status = %v, want approved", resp["status"])
	}
	findings, ok := resp["findings"].([]any)
	if !ok {
		t.Fatalf("field %q is not an array (got %T) in response: %v", "findings", resp["findings"], resp)
	}
	if len(findings) != 0 {
		t.Errorf("findings count = %d, want 0", len(findings))
	}
}

// TestDesignReviewE2E_MCPMissingTaskID verifies that design review fails when
// task_id is not provided.
func TestDesignReviewE2E_MCPMissingTaskID(t *testing.T) {
	mockBFF := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("BFF should not be called for missing task_id")
	}))
	defer mockBFF.Close()

	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	token := e2eutil.MakeE2EJWT(t, "notask@example.com", time.Now().Add(time.Hour))

	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	raw := s.CallTool("designs", map[string]any{
		"action": "review",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("design review without task_id should return isError")
	}
	text := result.Content[0].Text
	if !strings.Contains(text, "task_id") {
		t.Errorf("error should mention 'task_id', got: %q", text)
	}
}
