package e2eutil

import (
	"encoding/json"
	"testing"
)

type ListedMCPTool struct {
	Name        string         `json:"name"`
	InputSchema map[string]any `json:"inputSchema"`
}

func ListMCPTools(t *testing.T, s *MCPSession) []ListedMCPTool {
	t.Helper()

	resp := s.Send("tools/list", map[string]any{})
	if resp.Error != nil {
		t.Fatalf("tools/list returned error: %s", string(resp.Error))
	}

	var result struct {
		Tools []ListedMCPTool `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(result.Tools) == 0 {
		t.Fatal("tools/list returned no tools")
	}
	return result.Tools
}

func MustToolText(t *testing.T, raw json.RawMessage) string {
	t.Helper()

	result := ParseToolResult(t, raw)
	if result.IsError {
		if len(result.Content) > 0 {
			t.Fatalf("tool returned isError=true: %s", result.Content[0].Text)
		}
		t.Fatal("tool returned isError=true with no content")
	}
	if len(result.Content) == 0 {
		t.Fatal("tool result has no content")
	}
	return result.Content[0].Text
}

func MustToolJSONMap(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	return ToolObject(t, raw)
}
