package pluginproxy

import (
	"bytes"
	"encoding/json"
	"testing"
	"wefthq.dev/weft/internal/plugin"
)

func TestRenderOODAError_ShapeMatchesContract(t *testing.T) {
	var buf bytes.Buffer
	renderOODAError(&buf, "UNKNOWN_TOOL", "unknown tool", map[string]any{
		"available_tools": []any{"search"},
		"next_action":     "choose one of the available tools",
	}, plugin.ServingPluginIdentity{})

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["code"] != "UNKNOWN_TOOL" || got["message"] != "unknown tool" {
		t.Fatalf("envelope = %#v", got)
	}
	details, ok := got["details"].(map[string]any)
	if !ok {
		t.Fatalf("missing details: %#v", got)
	}
	if details["next_action"] != "choose one of the available tools" {
		t.Fatalf("details = %#v", details)
	}
}

func TestRenderOODAError_OmitsEmptyDetails(t *testing.T) {
	var buf bytes.Buffer
	renderOODAError(&buf, "TIMEOUT", "timed out", nil, plugin.ServingPluginIdentity{})

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := got["details"]; ok {
		t.Fatalf("details should be omitted: %#v", got)
	}
}
