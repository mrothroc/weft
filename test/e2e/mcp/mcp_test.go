package mcp

import (
	"bufio"
	"encoding/json"
	"io"
	"os/exec"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_Initialize(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Send a second initialize to verify server responds (the first one was in startMCP).
	// Instead, verify the initial handshake succeeded by listing tools.
	resp := s.Send("tools/list", map[string]any{})
	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal tools/list result: %v", err)
	}

	// The server should have responded; that proves initialize worked.
	if resp.Error != nil {
		t.Fatalf("tools/list returned error: %s", string(resp.Error))
	}
}

func TestMCP_ToolsList(t *testing.T) {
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
		if tool.Name == "projects" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("tools/list should include 'projects', got: %+v", result.Tools)
	}
}

func TestMCP_CreateProject(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	raw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "MCP Created",
	})

	project := e2eutil.ToolObject(t, raw)

	if project["name"] != "MCP Created" {
		t.Errorf("project name = %v, want %q", project["name"], "MCP Created")
	}
	if project["id"] == nil || project["id"] == "" {
		t.Error("project should have a non-empty ID")
	}
}

func TestMCP_ListProjects(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create a project first.
	s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "List Me",
	})

	// List should return a paginated response.
	raw := s.CallTool("projects", map[string]any{"action": "list"})
	text := e2eutil.ToolText(t, raw)

	projects := e2eutil.ExtractItems(t, text)

	if len(projects) != 1 {
		t.Errorf("expected 1 project, got %d", len(projects))
	}
	if projects[0]["name"] != "List Me" {
		t.Errorf("project name = %v, want %q", projects[0]["name"], "List Me")
	}
}

func TestMCP_GetProject(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create.
	createRaw := s.CallTool("projects", map[string]any{
		"action":      "create",
		"name":        "Get Me",
		"description": "Detailed",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	// Get.
	raw := s.CallTool("projects", map[string]any{
		"action": "get",
		"id":     id,
	})
	fetched := e2eutil.ToolObject(t, raw)

	if fetched["id"] != id {
		t.Errorf("fetched ID = %v, want %v", fetched["id"], id)
	}
	if fetched["name"] != "Get Me" {
		t.Errorf("fetched Name = %v, want %q", fetched["name"], "Get Me")
	}
	if fetched["description"] != "Detailed" {
		t.Errorf("fetched Description = %v, want %q", fetched["description"], "Detailed")
	}
}

func TestMCP_UpdateNameOnlyPreservesFields(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create with name and description.
	createRaw := s.CallTool("projects", map[string]any{
		"action":      "create",
		"name":        "Original",
		"description": "Keep this",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	// Update only the name.
	raw := s.CallTool("projects", map[string]any{
		"action": "update",
		"id":     id,
		"name":   "Renamed",
	})
	updated := e2eutil.ToolObject(t, raw)

	if updated["name"] != "Renamed" {
		t.Errorf("name should be updated, got %v", updated["name"])
	}
	if updated["description"] != "Keep this" {
		t.Errorf("description should be preserved, got %v", updated["description"])
	}
	if updated["status"] != "active" {
		t.Errorf("status should be preserved, got %v", updated["status"])
	}
}

func TestMCP_DeleteProject(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create.
	createRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Delete Me",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	// Delete.
	raw := s.CallTool("projects", map[string]any{
		"action": "delete",
		"id":     id,
	})
	text := e2eutil.ToolText(t, raw)
	if !strings.Contains(text, "deleted") {
		t.Errorf("delete response should contain 'deleted', got: %q", text)
	}
}

func TestMCP_GetDeletedProject(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	// Create and delete.
	createRaw := s.CallTool("projects", map[string]any{
		"action": "create",
		"name":   "Ghost",
	})
	created := e2eutil.ToolObject(t, createRaw)
	id := e2eutil.StringField(t, created, "id")

	s.CallTool("projects", map[string]any{
		"action": "delete",
		"id":     id,
	})

	// Get should return isError with "not found".
	raw := s.CallTool("projects", map[string]any{
		"action": "get",
		"id":     id,
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("get of deleted project should have isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "not found") {
		t.Errorf("error should mention 'not found', got: %+v", result.Content)
	}
}

func TestMCP_StdoutPurity(t *testing.T) {
	db := e2eutil.MCPDB(t)

	cmd := exec.Command(e2eutil.HeadBinary(t, "TestMCP_StdoutPurity"), "mcp")
	cmd.Dir = t.TempDir()
	cmd.Env = e2eutil.BuildTestEnv(cmd.Dir, db)

	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = nil

	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Send initialize.
	initReq, _ := json.Marshal(e2eutil.JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "initialize",
		Params: map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "purity-test", "version": "1.0.0"},
		},
	})
	_, _ = stdin.Write(initReq)
	_, _ = stdin.Write([]byte("\n"))

	// Send initialized notification.
	notif, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	_, _ = stdin.Write(notif)
	_, _ = stdin.Write([]byte("\n"))

	// Send a tools/call.
	callReq, _ := json.Marshal(e2eutil.JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      2,
		Method:  "tools/call",
		Params: map[string]any{
			"name":      "projects",
			"arguments": map[string]any{"action": "list"},
		},
	})
	_, _ = stdin.Write(callReq)
	_, _ = stdin.Write([]byte("\n"))

	// Close stdin to signal EOF and let the process finish.
	_ = stdin.Close()

	// Read all stdout.
	allOutput, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}

	_ = cmd.Wait()

	// Every non-empty line must be valid JSON.
	lines := strings.Split(string(allOutput), "\n")
	jsonLines := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		jsonLines++
		var raw json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Errorf("stdout line is not valid JSON: %q (error: %v)", line, err)
		}
	}

	if jsonLines == 0 {
		t.Error("expected at least one JSON-RPC response on stdout")
	}
}

func TestMCP_CreateWithoutName(t *testing.T) {
	db := e2eutil.MCPDB(t)
	s := e2eutil.StartMCP(t, db)

	raw := s.CallTool("projects", map[string]any{
		"action": "create",
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("create without name should have isError=true")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "missing required field: name") {
		t.Errorf("error should name the missing field, got: %+v", result.Content)
	}
}

func TestMCP_InitializeHasServerInfo(t *testing.T) {
	db := e2eutil.MCPDB(t)

	cmd := exec.Command(e2eutil.HeadBinary(t, "TestMCP_InitializeHasServerInfo"), "mcp")
	cmd.Dir = t.TempDir()
	cmd.Env = e2eutil.BuildTestEnv(cmd.Dir, db)

	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = nil

	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReader(stdout)

	// Send initialize.
	initReq, _ := json.Marshal(e2eutil.JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "initialize",
		Params: map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "info-test", "version": "1.0.0"},
		},
	})
	_, _ = stdin.Write(initReq)
	_, _ = stdin.Write([]byte("\n"))

	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read response: %v", err)
	}

	var resp e2eutil.JSONRPCResponse
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	serverInfo, ok := result["serverInfo"].(map[string]any)
	if !ok {
		t.Fatalf("expected serverInfo in result, got: %v", result)
	}

	name, _ := serverInfo["name"].(string)
	if name != "weft" {
		t.Errorf("serverInfo.name = %q, want %q", name, "weft")
	}
}
