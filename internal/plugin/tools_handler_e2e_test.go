package plugin

import (
	"context"
	"encoding/json"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// TestPluginToolRoundTrip verifies the full round-trip:
// 1. Register a tool handler on the ToolsHandler
// 2. Wire it to an EmbeddedTransport
// 3. Send a request via the transport (simulating what PluginProxyTool does)
// 4. Verify the response comes back correctly
func TestPluginToolRoundTrip(t *testing.T) {
	// Setup: create handler with a test tool.
	handler := NewToolsHandler()
	if err := handler.Register("test-tool", func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		var input map[string]any
		if err := json.Unmarshal(args, &input); err != nil {
			return nil, err
		}
		result := map[string]any{
			"echo":   input,
			"status": "ok",
		}
		return json.Marshal(result)
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Wire to transport.
	transport := NewEmbeddedTransport()
	if err := transport.RegisterHandler("tools", "handle", handler.HandlerFunc()); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	// Send request (same shape as PluginProxyTool.Handle sends).
	params := map[string]any{
		"tool": "test-tool",
		"arguments": map[string]any{
			"action": "list",
			"limit":  10,
		},
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}

	resp, err := transport.Send(context.Background(), &coreplugin.Request{
		Type:      "request",
		Component: "tools",
		Method:    "handle",
		Params:    paramsJSON,
		RequestID: "test-1",
	})
	if err != nil {
		t.Fatalf("transport.Send: %v", err)
	}

	// Verify response.
	if resp.Error != nil {
		t.Fatalf("protocol error: %s: %s", resp.Error.Code, resp.Error.Message)
	}

	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if result["status"] != "ok" {
		t.Errorf("result.status = %v, want ok", result["status"])
	}
	echo, ok := result["echo"].(map[string]any)
	if !ok {
		t.Fatalf("result.echo is %T, want map", result["echo"])
	}
	if echo["action"] != "list" {
		t.Errorf("echo.action = %v, want list", echo["action"])
	}
}

func TestPluginToolRoundTrip_UnknownTool(t *testing.T) {
	handler := NewToolsHandler()
	transport := NewEmbeddedTransport()
	if err := transport.RegisterHandler("tools", "handle", handler.HandlerFunc()); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	params, _ := json.Marshal(map[string]any{
		"tool":      "nonexistent",
		"arguments": map[string]any{},
	})

	_, err := transport.Send(context.Background(), &coreplugin.Request{
		Type:      "request",
		Component: "tools",
		Method:    "handle",
		Params:    params,
		RequestID: "test-2",
	})
	// EmbeddedTransport returns ProtocolError as a Go error.
	if err == nil {
		t.Fatal("expected error for unknown tool")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "UNKNOWN_TOOL" {
		t.Errorf("error code = %q, want UNKNOWN_TOOL", pe.Code)
	}
}

func TestPluginToolRoundTrip_HandlerError(t *testing.T) {
	handler := NewToolsHandler()
	if err := handler.Register("fail-tool", func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return nil, &ProtocolError{Code: "INTERNAL_ERROR", Message: "something broke"}
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	transport := NewEmbeddedTransport()
	if err := transport.RegisterHandler("tools", "handle", handler.HandlerFunc()); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	params, _ := json.Marshal(map[string]any{
		"tool":      "fail-tool",
		"arguments": map[string]any{},
	})

	_, err := transport.Send(context.Background(), &coreplugin.Request{
		Type:      "request",
		Component: "tools",
		Method:    "handle",
		Params:    params,
		RequestID: "test-3",
	})
	if err == nil {
		t.Fatal("expected error from failing handler")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "INTERNAL_ERROR" {
		t.Errorf("error code = %q, want INTERNAL_ERROR", pe.Code)
	}
}
