package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestHTTPStreaming_DoneEvent(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		result, _ := json.Marshal(map[string]string{"verdict": "approved"})
		resp, _ := json.Marshal(Response{Type: TypeResponse, Result: result})

		fmt.Fprintf(w, "event: progress\ndata: {\"percentage\":50,\"message\":\"analyzing\"}\n\n")
		fmt.Fprintf(w, "event: done\ndata: %s\n\n", string(resp))
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	var events []SSEEvent
	callback := func(e SSEEvent) {
		events = append(events, e)
	}

	resp, err := transport.SendStream(context.Background(), &Request{
		Component: "gates",
		Method:    "evaluate",
		RequestID: "s1",
	}, callback)

	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	if resp == nil {
		t.Fatal("expected non-nil response")
	}
	if resp.RequestID != "s1" {
		t.Errorf("request_id = %q, want %q", resp.RequestID, "s1")
	}
	if len(events) != 1 {
		t.Errorf("expected 1 intermediate event, got %d", len(events))
	}
	if events[0].Type != "progress" {
		t.Errorf("event type = %q, want %q", events[0].Type, "progress")
	}
}

func TestHTTPStreaming_ProgressEvents(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		fmt.Fprintf(w, "event: phase_start\ndata: {\"phase\":\"analysis\"}\n\n")
		fmt.Fprintf(w, "event: progress\ndata: {\"percentage\":25,\"message\":\"phase 1\"}\n\n")
		fmt.Fprintf(w, "event: finding\ndata: {\"severity\":\"warning\",\"category\":\"style\",\"message\":\"long line\"}\n\n")
		fmt.Fprintf(w, "event: progress\ndata: {\"percentage\":100,\"message\":\"done\"}\n\n")

		result, _ := json.Marshal(map[string]string{"verdict": "approved"})
		resp, _ := json.Marshal(Response{Type: TypeResponse, Result: result})
		fmt.Fprintf(w, "event: done\ndata: %s\n\n", string(resp))
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	var events []SSEEvent
	callback := func(e SSEEvent) {
		events = append(events, e)
	}

	resp, err := transport.SendStream(context.Background(), &Request{
		Component: "gates",
		RequestID: "s2",
	}, callback)

	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	if resp == nil {
		t.Fatal("expected response")
	}
	if len(events) != 4 {
		t.Errorf("expected 4 events, got %d", len(events))
	}

	// Verify event types.
	expectedTypes := []string{"phase_start", "progress", "finding", "progress"}
	for i, expected := range expectedTypes {
		if i < len(events) && events[i].Type != expected {
			t.Errorf("event[%d].Type = %q, want %q", i, events[i].Type, expected)
		}
	}
}

func TestHTTPStreaming_ServerError(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("internal error"))
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	_, err := transport.SendStream(context.Background(), &Request{
		Component: "gates",
		RequestID: "s3",
	}, nil)

	if err == nil {
		t.Fatal("expected error for 500 response")
	}
}

func TestHTTPStreaming_ContextCancellation(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// Write some data then hang.
		fmt.Fprintf(w, "event: progress\ndata: {\"percentage\":50}\n\n")
		w.(http.Flusher).Flush()
		// Wait for client to cancel.
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	transport := NewHTTPTransport(server.URL)

	go func() {
		// Cancel quickly.
		cancel()
	}()

	_, err := transport.SendStream(ctx, &Request{
		Component: "gates",
		RequestID: "s4",
	}, nil)

	// Should get an error from cancellation.
	if err == nil {
		t.Log("no error returned (connection may have completed before cancel)")
	}
}

func TestHTTPStreaming_NoDoneEvent(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "event: progress\ndata: {\"percentage\":50}\n\n")
		// Stream ends without done event.
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	_, err := transport.SendStream(context.Background(), &Request{
		Component: "gates",
		RequestID: "s5",
	}, nil)

	if err == nil {
		t.Fatal("expected error when stream ends without done event")
	}
}

func TestHTTPStreaming_NonDoneEventsRemainCallbackOnly(t *testing.T) {
	skipIfNoListener(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		_, _ = fmt.Fprintf(w, "event: progress\ndata: {\"percentage\":50}\n\n")
		_, _ = fmt.Fprintf(w, "event: usage\ndata: {\"tokens\":1540}\n\n")

		result, _ := json.Marshal(map[string]any{"verdict": "approved"})
		resp, _ := json.Marshal(Response{Type: TypeResponse, Result: result})
		_, _ = fmt.Fprintf(w, "event: done\ndata: %s\n\n", string(resp))
	}))
	defer server.Close()

	transport := NewHTTPTransport(server.URL)
	var events []SSEEvent
	resp, err := transport.SendStream(context.Background(), &Request{
		Component: "review",
		RequestID: "usage-s1",
	}, func(e SSEEvent) {
		events = append(events, e)
	})
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	if resp == nil {
		t.Fatal("expected response")
	}
	if strings.Contains(string(resp.Result), "tokens") {
		t.Fatalf("non-done event payload leaked into response result: %s", resp.Result)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want progress and usage callbacks", len(events))
	}
	if events[1].Type != "usage" || string(events[1].Data) != `{"tokens":1540}` {
		t.Fatalf("usage callback = %+v, want raw event payload", events[1])
	}
}

func TestHTTPStreaming_ProgressEvent_RoutesToWithProgressCallback(t *testing.T) {
	skipIfNoListener(t)

	// Capture warn-level slog output so we can assert nothing complained
	// about an unknown event type.
	var logBuf bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		_, _ = fmt.Fprintf(w, "event: progress\ndata: {\"percentage\":10,\"message\":\"hello\"}\n\n")

		result, _ := json.Marshal(map[string]string{"verdict": "approved"})
		resp, _ := json.Marshal(Response{Type: TypeResponse, Result: result})
		_, _ = fmt.Fprintf(w, "event: done\ndata: %s\n\n", string(resp))
	}))
	defer server.Close()

	// Attach a WithProgress callback via context. Use a mutex because
	// the parser invokes the callback on whichever goroutine the
	// scanner is running on; tests should not assume single-threaded
	// invocation.
	var (
		mu       sync.Mutex
		messages []string
	)
	ctx := WithProgress(context.Background(), func(msg string) {
		mu.Lock()
		defer mu.Unlock()
		messages = append(messages, msg)
	})

	transport := NewHTTPTransport(server.URL)
	resp, err := transport.SendStream(ctx, &Request{
		Component: "review",
		RequestID: "prog-s1",
	}, nil)
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	if resp == nil {
		t.Fatal("expected response")
	}

	mu.Lock()
	gotMessages := append([]string(nil), messages...)
	mu.Unlock()

	if len(gotMessages) != 1 {
		t.Fatalf("expected 1 progress message, got %d (%v)", len(gotMessages), gotMessages)
	}
	if gotMessages[0] != "hello" {
		t.Errorf("progress message = %q, want %q", gotMessages[0], "hello")
	}

	// Verify no warning was logged about an unknown event type.
	logs := logBuf.String()
	if strings.Contains(logs, "unknown SSE event") || strings.Contains(strings.ToLower(logs), "unknown event") {
		t.Errorf("unexpected unknown-event warning logged: %s", logs)
	}
}
