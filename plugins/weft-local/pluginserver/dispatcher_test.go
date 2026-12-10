package pluginserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestRegistry_HandleRequest_Found(t *testing.T) {
	t.Parallel()
	r := pluginserver.NewRegistry()
	r.Register("comp", "method", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	})
	result, err := r.HandleRequest(context.Background(), "req-1", "comp", "method", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var got map[string]bool
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !got["ok"] {
		t.Fatal("expected ok=true")
	}
}

func TestRegistry_HandleRequest_NoDelimiterCollision(t *testing.T) {
	t.Parallel()
	r := pluginserver.NewRegistry()
	r.Register("a.b", "c", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"route":"ab.c"}`), nil
	})
	r.Register("a", "b.c", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"route":"a.bc"}`), nil
	})

	tests := []struct {
		name      string
		component string
		method    string
		wantRoute string
	}{
		{
			name:      "dot in component",
			component: "a.b",
			method:    "c",
			wantRoute: "ab.c",
		},
		{
			name:      "dot in method",
			component: "a",
			method:    "b.c",
			wantRoute: "a.bc",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := r.HandleRequest(context.Background(), "req-1", tt.component, tt.method, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var got map[string]string
			if err := json.Unmarshal(result, &got); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if got["route"] != tt.wantRoute {
				t.Fatalf("route = %q, want %q", got["route"], tt.wantRoute)
			}
		})
	}
}

func TestRegistry_HandleRequest_NotFound(t *testing.T) {
	t.Parallel()
	r := pluginserver.NewRegistry()
	_, err := r.HandleRequest(context.Background(), "req-1", "comp", "missing", nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("error is not *transport.ProtocolError: %T %v", err, err)
	}
	if pe.Details["error_kind"] != "method_not_found" {
		t.Fatalf("missing method discriminator: %v", pe.Details)
	}
	if pe.Code != "NOT_FOUND" {
		t.Fatalf("Code = %q, want NOT_FOUND", pe.Code)
	}
}
