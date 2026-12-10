package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPTransport_PostEvaluate(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Errorf("method = %q, want POST", r.Method)
		}
		if r.URL.Path != "/gates/evaluate" {
			t.Errorf("path = %q, want /gates/evaluate", r.URL.Path)
		}
		if r.Header.Get("X-Request-ID") != "req_001" {
			t.Errorf("X-Request-ID = %q, want req_001", r.Header.Get("X-Request-ID"))
		}

		w.Header().Set("X-Request-ID", "req_001")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"score":       87.5,
			"disposition": "APPROVED",
		})
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	params, _ := json.Marshal(map[string]string{"artifact": "test"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := transport.Send(ctx, &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    params,
		RequestID: "req_001",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	var result map[string]interface{}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if result["disposition"] != "APPROVED" {
		t.Errorf("disposition = %v, want APPROVED", result["disposition"])
	}
}

func TestHTTPTransport_GetMethod(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("method = %q, want GET", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"id": "123"})
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	resp, err := transport.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    "get",
		Params:    json.RawMessage(`{}`),
		RequestID: "req_002",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if resp.Result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestHTTPTransport_NotFound(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte("task 456 not found"))
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	_, err := transport.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    "get",
		Params:    json.RawMessage(`{}`),
		RequestID: "req_003",
	})
	if err == nil {
		t.Fatal("expected error for 404")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T", err)
	}
	if pe.Code != "NOT_FOUND" {
		t.Errorf("code = %q, want NOT_FOUND", pe.Code)
	}
}

func TestHTTPTransport_BadRequest(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte("invalid request"))
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	_, err := transport.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    "create",
		Params:    json.RawMessage(`{}`),
		RequestID: "req_004",
	})
	if err == nil {
		t.Fatal("expected error for 400")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T", err)
	}
	if pe.Code != ProtocolCodeInvalid {
		t.Errorf("code = %q, want %q", pe.Code, ProtocolCodeInvalid)
	}
}

func TestHTTPTransport_RequestID(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", r.Header.Get("X-Request-ID"))
		json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	resp, err := transport.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    json.RawMessage(`{}`),
		RequestID: "custom-id-123",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if resp.RequestID != "custom-id-123" {
		t.Errorf("RequestID = %q, want %q", resp.RequestID, "custom-id-123")
	}
}
