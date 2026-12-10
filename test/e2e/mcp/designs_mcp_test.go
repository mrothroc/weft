package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

const e2eMCPDesignAuthor = "e2e-mcp-design-author"

func TestMCP_CreateDesign(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Design Project", "Design target")

	raw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	design := e2eutil.ToolObject(t, raw)
	if design["task_id"] != taskID {
		t.Errorf("task_id = %v, want %v", design["task_id"], taskID)
	}
	if design["status"] != "draft" {
		t.Errorf("status = %v, want draft", design["status"])
	}
	if design["content"] != testfixture.CanonicalDesign(e2eutil.ValidDesignContent) {
		t.Error("content mismatch")
	}
	if design["id"] == nil || design["id"] == "" {
		t.Error("design should have a non-empty ID")
	}
}

func TestMCP_ListDesigns(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID1 := e2eutil.CreateProjectAndTask(t, s, "MCP List Designs P1", "Task 1")
	_, taskID2 := e2eutil.CreateProjectAndTask(t, s, "MCP List Designs P2", "Task 2")

	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID1, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID2, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))

	raw := s.CallTool("designs", map[string]any{"action": "list", "all_projects": true})
	text := e2eutil.ToolText(t, raw)
	designs := e2eutil.ExtractItems(t, text)
	if len(designs) != 2 {
		t.Errorf("expected 2 designs, got %d", len(designs))
	}
}

func TestMCP_GetDesign(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Get Design Project", "Get design task")

	createRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("designs", map[string]any{"action": "get", "id": id})
	fetched := e2eutil.ToolObject(t, raw)

	if fetched["id"] != id {
		t.Errorf("id = %v, want %v", fetched["id"], id)
	}
	if fetched["content"] != testfixture.CanonicalDesign(e2eutil.ValidDesignContent) {
		t.Error("content mismatch")
	}
}

func TestMCP_GetDesignByTask(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP GetByTask Project", "GetByTask task")

	createRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	created := e2eutil.ToolObject(t, createRaw)
	expectedID := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("designs", map[string]any{"action": "get_by_task", "task_id": taskID})
	fetched := e2eutil.ToolObject(t, raw)

	if fetched["id"] != expectedID {
		t.Errorf("id = %v, want %v", fetched["id"], expectedID)
	}
	if fetched["task_id"] != taskID {
		t.Errorf("task_id = %v, want %v", fetched["task_id"], taskID)
	}
}

func TestMCP_UpdateDesign(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Update Design Project", "Update design task")

	createRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	// Update status to rejected. (A direct approval needs an audited
	// operator override, covered in mcp_contract_test.go; rejected
	// exercises the same status-update plumbing without one.)
	raw := s.CallTool("designs", map[string]any{
		"action": "update",
		"id":     id,
		"status": "rejected",
	})
	updated := e2eutil.ToolObject(t, raw)

	if updated["status"] != "rejected" {
		t.Errorf("status = %v, want rejected", updated["status"])
	}
	// Content should be preserved.
	if updated["content"] != testfixture.CanonicalDesign(e2eutil.ValidDesignContent) {
		t.Error("content should be preserved after status update")
	}
}

func TestMCP_UpdateDesignContent(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Update Content Project", "Update content task")

	createRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "update", "id": id}, e2eutil.UpdatedDesignContent))
	updated := e2eutil.ToolObject(t, raw)

	if updated["content"] != testfixture.CanonicalDesign(e2eutil.UpdatedDesignContent) {
		t.Error("content mismatch after update")
	}
	// Status should be preserved as draft.
	if updated["status"] != "draft" {
		t.Errorf("status should be preserved, got %v", updated["status"])
	}
}

func TestMCP_DeleteDesign(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Delete Design Project", "Delete design task")

	createRaw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	raw := s.CallTool("designs", map[string]any{"action": "delete", "id": id})
	text := e2eutil.ToolText(t, raw)
	if !strings.Contains(text, "deleted") {
		t.Errorf("delete response should contain 'deleted', got: %q", text)
	}

	// Verify gone.
	getRaw := s.CallTool("designs", map[string]any{"action": "get", "id": id})
	result := e2eutil.ParseToolResult(t, getRaw)
	if !result.IsError {
		t.Fatal("get deleted design should have isError=true")
	}
}

func TestMCP_CreateDesignMissingTaskID(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	raw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("create without task_id should have isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "missing required field: task_id") {
		t.Errorf("error should name the missing field, got: %+v", result.Content)
	}
}

func TestMCP_CreateDesignMissingSectionsNowAllowed(t *testing.T) {
	// Decision 43dde650-ea52-497c-b053-f975f2a3938a: the review GATE is the
	// completeness gate, not create-validation. A missing-section design must
	// be creatable through the normal create flow so the design review gate
	// can emit the CRITICAL/Completeness needs_revision finding.
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Missing Sections Project", "Missing sections task")

	raw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, "<problem_analysis>Only one section</problem_analysis>"))
	result := e2eutil.ParseToolResult(t, raw)
	if result.IsError {
		t.Fatalf("create with missing sections should now succeed (review gate owns completeness), got error: %+v", result.Content)
	}
}

func TestMCP_CreateDesignDuplicateTaskID(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID := e2eutil.CreateProjectAndTask(t, s, "MCP Dup Design Project", "Dup design task")

	// First design should succeed.
	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))

	// Second design with same task_id should fail.
	raw := s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("duplicate task_id should have isError=true")
	}
}

func TestMCP_GetDesignByTaskNotFound(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	preWrite := e2eutil.ParseToolResult(t, s.CallTool("designs", map[string]any{
		"action":  "get_by_task",
		"task_id": "nonexistent-task-id",
	}))
	if !preWrite.IsError || len(preWrite.Content) == 0 {
		t.Fatalf("pre-write read should refuse, got: %+v", preWrite)
	}
	var refusal struct{ Code, Message string }
	if err := json.Unmarshal([]byte(preWrite.Content[0].Text), &refusal); err != nil {
		t.Fatalf("decode pre-write refusal: %v", err)
	}
	canonical := filepath.Join(s.Cmd.Dir, ".weft", "sdlc.db")
	if refusal.Code != "STORE_READ_REFUSED" || !strings.Contains(refusal.Message, db) || !strings.Contains(refusal.Message, canonical) {
		t.Fatalf("pre-write refusal should name selected and canonical paths, got: %+v", refusal)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("pre-write read materialized store: %v", err)
	}
	project := e2eutil.ToolObject(t, s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "MCP Missing Design Project",
	}))
	if e2eutil.StringField(t, project, "id") == "" {
		t.Fatal("project create should return an id")
	}
	if _, err := os.Stat(db); err != nil {
		t.Fatalf("project write did not create store: %v", err)
	}

	raw := s.CallTool("designs", map[string]any{
		"action":  "get_by_task",
		"task_id": "nonexistent-task-id",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("get_by_task for nonexistent task should have isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "not found") {
		t.Errorf("error should mention 'not found', got: %+v", result.Content)
	}
}

func TestMCP_ListDesignsFilterByTaskID(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	_, taskID1 := e2eutil.CreateProjectAndTask(t, s, "MCP Filter Project 1", "Filter task 1")
	_, taskID2 := e2eutil.CreateProjectAndTask(t, s, "MCP Filter Project 2", "Filter task 2")

	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID1, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))
	s.CallTool("designs", testfixture.DesignInput(map[string]any{"action": "create", "task_id": taskID2, "agent_id": e2eMCPDesignAuthor}, e2eutil.ValidDesignContent))

	// Filter by task_id should return only one.
	raw := s.CallTool("designs", map[string]any{"action": "list", "all_projects": true, "task_id": taskID1})
	text := e2eutil.ToolText(t, raw)
	designs := e2eutil.ExtractItems(t, text)
	if len(designs) != 1 {
		t.Errorf("expected 1 design with task_id filter, got %d", len(designs))
	}
	if len(designs) > 0 && designs[0]["task_id"] != taskID1 {
		t.Errorf("filtered design task_id = %v, want %v", designs[0]["task_id"], taskID1)
	}
}

func TestMCP_ToolsListIncludesDesigns(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	resp := s.Send("tools/list", map[string]any{})
	var result struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}

	found := false
	for _, tool := range result.Tools {
		if tool.Name == "designs" {
			found = true
			break
		}
	}
	if !found {
		names := make([]string, len(result.Tools))
		for i, tool := range result.Tools {
			names[i] = tool.Name
		}
		t.Errorf("tools/list should include 'designs', got: %v", names)
	}
}
