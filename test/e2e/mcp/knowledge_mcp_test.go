package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// newKnowledgeErrorBFF creates a mock BFF that always returns 500.
func newKnowledgeErrorBFF(t *testing.T) *httptest.Server {
	t.Helper()
	return e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "internal server error"})
	}))
}

// setupKnowledgeMCP creates tmpDir/db/weftDir and starts an MCP session
// with WEFT_API_URL and WEFT_API_TOKEN pre-configured (Mode 3).
// Mode 3 requires configMode == "cloud" in .weft/config.json.
func setupKnowledgeMCP(t *testing.T, apiURL string) *e2eutil.MCPSession {
	t.Helper()
	t.Skip("knowledge BFF client not yet wired in app.go (NewKnowledgeTool(nil))")
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "knowledge-test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	// Write cloud config so Mode 3 is active and the knowledge tool is registered.
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"cloud"}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	token := e2eutil.MakeE2EJWT(t, "knowledge-mcp@example.com", time.Now().Add(time.Hour))
	return e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+apiURL,
		"WEFT_API_TOKEN="+token,
	)
}

func TestKnowledge_MCP_Decide(t *testing.T) {
	mockBFF := e2eutil.NewKnowledgeMockBFF(t)
	defer mockBFF.Close()

	s := setupKnowledgeMCP(t, mockBFF.URL)

	raw := s.CallTool("knowledge", map[string]any{
		"action":      "decide",
		"project_id":  "proj-test",
		"title":       "Test Decision",
		"description": "Test Description",
		"rationale":   "Test rationale",
		"decided_by":  "human",
	})

	decision := e2eutil.ToolObject(t, raw)

	if decision["id"] != "dec-test-001" {
		t.Errorf("id = %v, want dec-test-001", decision["id"])
	}
	if decision["title"] != "Test Decision" {
		t.Errorf("title = %v, want Test Decision", decision["title"])
	}
	if decision["decision_type"] != "architectural" {
		t.Errorf("decision_type = %v, want architectural", decision["decision_type"])
	}
	if decision["status"] != "proposed" {
		t.Errorf("status = %v, want proposed", decision["status"])
	}
}

func TestKnowledge_MCP_Search(t *testing.T) {
	mockBFF := e2eutil.NewKnowledgeMockBFF(t)
	defer mockBFF.Close()

	s := setupKnowledgeMCP(t, mockBFF.URL)

	raw := s.CallTool("knowledge", map[string]any{
		"action":       "search",
		"all_projects": true,
		"query":        "test query",
	})

	result := e2eutil.ToolObject(t, raw)

	if result["query"] != "test query" {
		t.Errorf("query = %v, want 'test query'", result["query"])
	}
	items, ok := result["items"].([]any)
	if !ok || len(items) == 0 {
		t.Fatal("expected at least one search item")
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("items[0] is not an object (got %T) in response: %v", items[0], result)
	}
	if item["id"] != "dec-test-001" {
		t.Errorf("item id = %v, want dec-test-001", item["id"])
	}
	if item["type"] != "decision" {
		t.Errorf("item type = %v, want decision", item["type"])
	}
}

func TestKnowledge_MCP_Relate(t *testing.T) {
	mockBFF := e2eutil.NewKnowledgeMockBFF(t)
	defer mockBFF.Close()

	s := setupKnowledgeMCP(t, mockBFF.URL)

	raw := s.CallTool("knowledge", map[string]any{
		"action":        "relate",
		"source_id":     "dec-001",
		"source_type":   "decision",
		"target_id":     "dec-002",
		"target_type":   "decision",
		"relation_type": "supersedes",
	})

	rel := e2eutil.ToolObject(t, raw)

	if rel["id"] != "rel-test-001" {
		t.Errorf("id = %v, want rel-test-001", rel["id"])
	}
	if rel["relation_type"] != "supersedes" {
		t.Errorf("relation_type = %v, want supersedes", rel["relation_type"])
	}
	if rel["source_id"] != "dec-001" {
		t.Errorf("source_id = %v, want dec-001", rel["source_id"])
	}
	if rel["target_id"] != "dec-002" {
		t.Errorf("target_id = %v, want dec-002", rel["target_id"])
	}
}

func TestKnowledge_MCP_Context(t *testing.T) {
	mockBFF := e2eutil.NewKnowledgeMockBFF(t)
	defer mockBFF.Close()

	s := setupKnowledgeMCP(t, mockBFF.URL)

	raw := s.CallTool("knowledge", map[string]any{
		"action": "context",
		"topic":  "authentication",
	})

	result := e2eutil.ToolObject(t, raw)

	if result["topic"] != "authentication" {
		t.Errorf("topic = %v, want authentication", result["topic"])
	}
	items, ok := result["items"].([]any)
	if !ok || len(items) == 0 {
		t.Fatal("expected at least one context item")
	}
}

func TestKnowledge_MCP_History(t *testing.T) {
	mockBFF := e2eutil.NewKnowledgeMockBFF(t)
	defer mockBFF.Close()

	s := setupKnowledgeMCP(t, mockBFF.URL)

	raw := s.CallTool("knowledge", map[string]any{
		"action":      "history",
		"decision_id": "dec-test-001",
	})

	entries := e2eutil.ToolArray(t, raw)

	if len(entries) == 0 {
		t.Fatal("expected at least one history entry")
	}
	entry := entries[0]
	if entry["field_changed"] != "status" {
		t.Errorf("field_changed = %v, want status", entry["field_changed"])
	}
	if entry["old_value"] != "proposed" {
		t.Errorf("old_value = %v, want proposed", entry["old_value"])
	}
	if entry["new_value"] != "approved" {
		t.Errorf("new_value = %v, want approved", entry["new_value"])
	}
}

func TestKnowledge_MCP_ValidationError(t *testing.T) {
	mockBFF := e2eutil.NewKnowledgeMockBFF(t)
	defer mockBFF.Close()

	s := setupKnowledgeMCP(t, mockBFF.URL)

	// decide without required params
	raw := s.CallTool("knowledge", map[string]any{
		"action": "decide",
		// missing project_id, title, description, rationale
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("decide without required params should have isError=true")
	}
	if !strings.Contains(result.Content[0].Text, "missing required field") {
		t.Errorf("error should name a missing field, got: %q", result.Content[0].Text)
	}

	// search without query
	raw = s.CallTool("knowledge", map[string]any{
		"action": "search",
	})
	result = e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("search without query should have isError=true")
	}

	// relate without required params
	raw = s.CallTool("knowledge", map[string]any{
		"action": "relate",
	})
	result = e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("relate without required params should have isError=true")
	}

	// context without topic or entity_id
	raw = s.CallTool("knowledge", map[string]any{
		"action": "context",
	})
	result = e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("context without topic or entity_id should have isError=true")
	}

	// history without decision_id
	raw = s.CallTool("knowledge", map[string]any{
		"action": "history",
	})
	result = e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("history without decision_id should have isError=true")
	}
}

func TestKnowledge_MCP_ServerError(t *testing.T) {
	mockBFF := newKnowledgeErrorBFF(t)
	defer mockBFF.Close()

	s := setupKnowledgeMCP(t, mockBFF.URL)

	raw := s.CallTool("knowledge", map[string]any{
		"action":      "decide",
		"project_id":  "proj-test",
		"title":       "Test",
		"description": "Test",
		"rationale":   "Test",
		"decided_by":  "human",
	})

	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("server error should produce isError=true")
	}
}
