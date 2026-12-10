package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_ConfigSetRejectsBooleanProcessValue(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "mcp-test.db")
	if err := os.MkdirAll(filepath.Join(tmpDir, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}

	s := e2eutil.StartMCPInDir(t, db, tmpDir)

	raw := s.CallTool("config", map[string]any{
		"action": "set",
		"key":    "process",
		"value":  true,
	})
	result := e2eutil.ParseToolResult(t, raw)
	if !result.IsError {
		t.Fatal("expected isError=true")
	}

	payloadText := result.Content[0].Text
	var payload map[string]any
	if err := json.Unmarshal([]byte(payloadText), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v\npayload: %s", err, payloadText)
	}
	if payload["code"] != "invalid_config_type" {
		t.Fatalf("code = %v, want invalid_config_type", payload["code"])
	}
	if payload["key"] != "process" {
		t.Fatalf("key = %v, want process", payload["key"])
	}
	msg, _ := payload["message"].(string)
	if !strings.Contains(msg, "process") {
		t.Fatalf("message should mention process, got %q", msg)
	}
}
