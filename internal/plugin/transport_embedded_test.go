package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func TestEmbeddedTransport_RegisterAndSend(t *testing.T) {
	tr := NewEmbeddedTransport()

	if err := tr.RegisterHandler("gates", "evaluate", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var request struct {
			GateName string `json:"gate_name"`
		}
		if err := json.Unmarshal(params, &request); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"gate_name": request.GateName, "passed": true, "violations": []any{}})
	}); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	resp, err := tr.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    json.RawMessage(`{"gate_name":"inspect","evidence_json":"{}"}`),
		RequestID: "req-1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.RequestID != "req-1" {
		t.Errorf("got request_id %q, want %q", resp.RequestID, "req-1")
	}
	if want := `{"gate_name":"inspect","passed":true,"violations":[]}`; string(resp.Result) != want {
		t.Errorf("got result %s, want %s", resp.Result, want)
	}
	if resp.Error != nil {
		t.Errorf("unexpected error in response: %v", resp.Error)
	}
}

func TestEmbeddedTransport_HandlerNotFound(t *testing.T) {
	tr := NewEmbeddedTransport()

	_, err := tr.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		RequestID: "req-2",
	})
	if err == nil {
		t.Fatal("expected error for unregistered handler")
	}

	protocolErr, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected *ProtocolError, got %T", err)
	}
	if protocolErr.Code != "NOT_FOUND" {
		t.Errorf("got error code %q, want %q", protocolErr.Code, "NOT_FOUND")
	}
}

func TestEmbeddedTransport_ErrorPropagation(t *testing.T) {
	tr := NewEmbeddedTransport()

	if err := tr.RegisterHandler("gates", "evaluate", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return nil, fmt.Errorf("evaluation failed: invalid input")
	}); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	_, err := tr.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    json.RawMessage(`{}`),
		RequestID: "req-3",
	})
	if err == nil {
		t.Fatal("expected error from handler")
	}

	protocolErr, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected *ProtocolError, got %T", err)
	}
	if protocolErr.Code != "HANDLER_ERROR" {
		t.Errorf("got error code %q, want %q", protocolErr.Code, "HANDLER_ERROR")
	}
	if protocolErr.Message != "evaluation failed: invalid input" {
		t.Errorf("got message %q, want %q", protocolErr.Message, "evaluation failed: invalid input")
	}
}

func TestEmbeddedTransport_ProtocolErrorPassthrough(t *testing.T) {
	tr := NewEmbeddedTransport()

	if err := tr.RegisterHandler("gates", "evaluate", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return nil, &ProtocolError{Code: "INVALID", Message: "bad params"}
	}); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	_, err := tr.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    json.RawMessage(`{}`),
		RequestID: "req-4",
	})
	if err == nil {
		t.Fatal("expected error from handler")
	}

	protocolErr, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected *ProtocolError, got %T", err)
	}
	if protocolErr.Code != "INVALID" {
		t.Errorf("got error code %q, want %q", protocolErr.Code, "INVALID")
	}
	if protocolErr.Message != "bad params" {
		t.Errorf("got message %q, want %q", protocolErr.Message, "bad params")
	}
}

func TestEmbeddedTransport_MultipleHandlers(t *testing.T) {
	tr := NewEmbeddedTransport()

	for _, reg := range []struct {
		component, method string
		result            string
	}{
		{"gates", "evaluate", `"gate-result"`},
		{"gates", "list", `["gate1","gate2"]`},
		{"resources", "get", `"resource-result"`},
	} {
		r := reg // capture
		if err := tr.RegisterHandler(r.component, r.method, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(r.result), nil
		}); err != nil {
			t.Fatalf("RegisterHandler(%s, %s): %v", r.component, r.method, err)
		}
	}

	tests := []struct {
		component string
		method    string
		want      string
	}{
		{"gates", "evaluate", `"gate-result"`},
		{"gates", "list", `["gate1","gate2"]`},
		{"resources", "get", `"resource-result"`},
	}

	for _, tt := range tests {
		resp, err := tr.Send(context.Background(), &Request{
			Type:      TypeRequest,
			Component: tt.component,
			Method:    tt.method,
			RequestID: fmt.Sprintf("req-%s-%s", tt.component, tt.method),
		})
		if err != nil {
			t.Errorf("%s.%s: unexpected error: %v", tt.component, tt.method, err)
			continue
		}
		if string(resp.Result) != tt.want {
			t.Errorf("%s.%s: got %s, want %s", tt.component, tt.method, resp.Result, tt.want)
		}
	}
}

func TestEmbeddedTransport_ContextCancellation(t *testing.T) {
	tr := NewEmbeddedTransport()

	if err := tr.RegisterHandler("gates", "evaluate", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	_, err := tr.Send(ctx, &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		RequestID: "req-ctx",
	})
	if err == nil {
		t.Fatal("expected error from cancelled context")
	}
}

func TestEmbeddedTransport_Listen(t *testing.T) {
	tr := NewEmbeddedTransport()
	ch := tr.Listen(context.Background())

	// Embedded transport returns a closed channel (no async messages).
	_, ok := <-ch
	if ok {
		t.Error("expected Listen channel to be closed")
	}
}

func TestEmbeddedTransport_Close(t *testing.T) {
	tr := NewEmbeddedTransport()

	if err := tr.RegisterHandler("gates", "evaluate", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}); err != nil {
		t.Fatalf("RegisterHandler: %v", err)
	}

	if err := tr.Close(); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}

	// After close, Send should return an error.
	_, err := tr.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		RequestID: "req-after-close",
	})
	if err == nil {
		t.Error("expected error after Close")
	}
}

func TestEmbeddedTransport_ImplementsTransport(t *testing.T) {
	var _ Transport = (*EmbeddedTransport)(nil)
}
