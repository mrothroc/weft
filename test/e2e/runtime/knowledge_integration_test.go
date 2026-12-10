package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestKnowledge_Integration_MCPToolRegistered verifies that the "knowledge"
// tool IS in the MCP tools/list response in local mode (Mode 1). It is local
// plugin-backed (decide/search/relate/context/history all run against the local
// SQLite decision store), so it is always available — at parity with the CLI.
func TestKnowledge_Integration_MCPToolRegistered(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "integration-test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	s := e2eutil.StartMCPInDir(t, db, tmpDir)

	resp := s.Send("tools/list", map[string]any{})
	var result struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}

	var found bool
	for _, tool := range result.Tools {
		if tool.Name == "knowledge" {
			found = true
		}
	}
	if !found {
		t.Error("tools/list should include 'knowledge' in local mode (local plugin-backed)")
	}
}

// TestKnowledge_Integration_MCPLocalBackendWorks verifies that the knowledge
// tool is fully functional over MCP in local mode (Mode 1 / basic), at parity
// with the CLI. The local weft-local subprocess backs the full knowledge graph
// against the local SQLite decision store:
//
//   - MCP knowledge search succeeds with a real result envelope (no
//     "tool not found" — the tool is visible — and no PROVIDER_UNAVAILABLE).
//   - MCP knowledge decide creates a decision in the local store, and that
//     decision is then retrievable via MCP knowledge search.
//   - The CLI exposes the same backend, so both surfaces agree.
//
// This replaces the prior transitional asymmetry (MCP hid the tool while the CLI
// worked); the un-gating + local decide fix made MCP and CLI consistent. Do NOT
// reintroduce the "tool not found" assertion.
func TestKnowledge_Integration_MCPLocalBackendWorks(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "consistency-test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL=", "WEFT_MODE=", "WEFT_API_TOKEN=", "WEFT_AUTH_TOKEN=",
	)

	preWrite := e2eutil.ParseToolResult(t, s.CallTool("knowledge", map[string]any{
		"action":       "search",
		"all_projects": true,
		"query":        "test",
	}))
	if !preWrite.IsError || len(preWrite.Content) == 0 {
		t.Fatalf("pre-write read should refuse, got: %+v", preWrite)
	}
	var refusal struct{ Code, Message string }
	if err := json.Unmarshal([]byte(preWrite.Content[0].Text), &refusal); err != nil {
		t.Fatalf("decode pre-write refusal: %v", err)
	}
	canonical := filepath.Join(tmpDir, ".weft", "sdlc.db")
	if refusal.Code != "STORE_READ_REFUSED" || !strings.Contains(refusal.Message, db) || !strings.Contains(refusal.Message, canonical) {
		t.Fatalf("pre-write refusal should name selected and canonical paths, got: %+v", refusal)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("pre-write read materialized store: %v", err)
	}

	// Create a project first (decisions require a real project_id FK).
	projObj := e2eutil.ToolObject(t, s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "MCP Knowledge Project",
	}))
	projectID, _ := projObj["id"].(string)
	if projectID == "" {
		t.Fatalf("project create should return an id, got: %v", projObj)
	}
	if _, err := os.Stat(db); err != nil {
		t.Fatalf("project write did not create store: %v", err)
	}

	// MCP: knowledge tool is visible and search succeeds with a result envelope.
	searchResult := e2eutil.ParseToolResult(t, s.CallTool("knowledge", map[string]any{
		"action":       "search",
		"all_projects": true,
		"query":        "test",
	}))
	if searchResult.IsError {
		t.Fatalf("MCP knowledge search should succeed in local mode, got error: %s", searchResult.Content[0].Text)
	}
	if !strings.Contains(searchResult.Content[0].Text, `"corpus_size":0`) ||
		!strings.Contains(searchResult.Content[0].Text, "has not reached the search projection") {
		t.Errorf("MCP knowledge search should expose corpus size and projection-delay guidance, got: %s", searchResult.Content[0].Text)
	}

	// MCP: knowledge decide creates a decision in the local decision store.
	decideResult := e2eutil.ParseToolResult(t, s.CallTool("knowledge", map[string]any{
		"action":      "decide",
		"project_id":  projectID,
		"title":       "Adopt MCP local knowledge",
		"description": "Knowledge is local plugin-backed over MCP",
		"rationale":   "MCP/CLI parity",
		"decided_by":  "human",
	}))
	if decideResult.IsError {
		t.Fatalf("MCP knowledge decide should succeed in local mode, got error: %s", decideResult.Content[0].Text)
	}

	// The decision persisted: MCP knowledge search finds it.
	foundRaw := s.CallTool("knowledge", map[string]any{
		"action":     "search",
		"project_id": projectID,
		"query":      "Adopt MCP local knowledge",
	})
	if !strings.Contains(e2eutil.ToolText(t, foundRaw), "Adopt MCP local knowledge") {
		t.Errorf("MCP search should find the decision created via MCP decide, got: %q", e2eutil.ToolText(t, foundRaw))
	}

	// CLI: plugin-proxied to the same local weft-local subprocess; succeeds with
	// a result envelope (no PROVIDER_UNAVAILABLE), confirming MCP/CLI parity.
	cliStdout, cliStderr, cliErr := e2eutil.RunCLIInDirWithEnv(t, db, tmpDir,
		[]string{"WEFT_API_URL=", "WEFT_API_TOKEN=", "WEFT_AUTH_TOKEN="},
		"knowledge", "search", "--project-id", projectID, "--query", "test",
	)
	if cliErr != nil {
		t.Fatalf("CLI knowledge search should succeed in local mode: %v\nstderr: %s", cliErr, cliStderr)
	}
	if !strings.Contains(cliStdout, "items") {
		t.Errorf("CLI knowledge search should return a result envelope, got: %q", cliStdout)
	}
}

// TestKnowledge_Integration_FullPipeline tests a full workflow with mock BFF:
// login -> decide -> search -> relate -> history.
func TestKnowledge_Integration_FullPipeline(t *testing.T) {
	t.Skip("knowledge BFF client not yet wired in app.go (NewKnowledgeTool(nil))")
	mockBFF := e2eutil.NewKnowledgeMockBFF(t)
	defer mockBFF.Close()

	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "pipeline-test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	// Mode 3 requires configMode == "cloud" so the knowledge tool is registered.
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"cloud"}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	token := e2eutil.MakeE2EJWT(t, "pipeline@example.com", time.Now().Add(time.Hour))
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL="+mockBFF.URL,
		"WEFT_API_TOKEN="+token,
	)

	// Step 1: Decide — create a decision.
	decideRaw := s.CallTool("knowledge", map[string]any{
		"action":      "decide",
		"project_id":  "proj-pipeline",
		"title":       "Pipeline Decision",
		"description": "Testing the full pipeline",
		"rationale":   "E2E test",
		"decided_by":  "human",
	})
	decision := e2eutil.ToolObject(t, decideRaw)
	decisionID, _ := decision["id"].(string)
	if decisionID == "" {
		t.Fatal("decision ID should not be empty")
	}

	// Step 2: Search — find decisions.
	searchRaw := s.CallTool("knowledge", map[string]any{
		"action":     "search",
		"project_id": "proj-pipeline",
		"query":      "pipeline",
	})
	searchData := e2eutil.ToolObject(t, searchRaw)
	items, ok := searchData["items"].([]any)
	if !ok || len(items) == 0 {
		t.Fatal("search should return items")
	}

	// Step 3: Relate — use the decision ID from step 1.
	relateRaw := s.CallTool("knowledge", map[string]any{
		"action":        "relate",
		"source_id":     decisionID,
		"source_type":   "decision",
		"target_id":     "dec-other",
		"target_type":   "decision",
		"relation_type": "influences",
	})
	relateResult := e2eutil.ParseToolResult(t, relateRaw)
	if relateResult.IsError {
		t.Fatalf("relate failed: %s", relateResult.Content[0].Text)
	}

	// Step 4: History — check history for the decision.
	historyRaw := s.CallTool("knowledge", map[string]any{
		"action":      "history",
		"decision_id": decisionID,
	})
	entries := e2eutil.ToolArray(t, historyRaw)
	if len(entries) == 0 {
		t.Fatal("history should return entries")
	}
}
