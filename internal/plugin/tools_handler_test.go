package plugin

import (
	"context"
	"encoding/json"
	"testing"
)

func TestToolsHandler_Dispatch(t *testing.T) {
	h := NewToolsHandler()
	if err := h.Register("echo", func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return args, nil
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	handler := h.HandlerFunc()

	params, _ := json.Marshal(toolInvocation{
		Tool:      "echo",
		Arguments: json.RawMessage(`{"msg":"hello"}`),
	})

	result, err := handler(context.Background(), params)
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if string(result) != `{"msg":"hello"}` {
		t.Errorf("result = %s, want {\"msg\":\"hello\"}", string(result))
	}
}

func TestToolsHandler_UnknownTool(t *testing.T) {
	h := NewToolsHandler()
	handler := h.HandlerFunc()

	params, _ := json.Marshal(toolInvocation{Tool: "nonexistent"})

	_, err := handler(context.Background(), params)
	if err == nil {
		t.Fatal("expected error for unknown tool")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T", err)
	}
	if pe.Code != "UNKNOWN_TOOL" {
		t.Errorf("error code = %q, want UNKNOWN_TOOL", pe.Code)
	}
}

func TestToolsHandler_InvalidParams(t *testing.T) {
	h := NewToolsHandler()
	handler := h.HandlerFunc()

	_, err := handler(context.Background(), json.RawMessage(`{bad json`))
	if err == nil {
		t.Fatal("expected error for invalid params")
	}
}

func TestToolsHandler_DuplicateReturnsError(t *testing.T) {
	h := NewToolsHandler()
	if err := h.Register("foo", func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return nil, nil
	}); err != nil {
		t.Fatalf("first Register: %v", err)
	}

	err := h.Register("foo", func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return nil, nil
	})
	if err == nil {
		t.Fatal("expected error on duplicate registration")
	}
}
