package pluginserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestServerRequestDeadline(t *testing.T) {
	t.Parallel()
	deadline := time.Now().UTC().Add(time.Hour)
	registry := pluginserver.NewRegistry()
	var mu sync.Mutex
	seen := make(map[string]string)
	registry.Register("example", "invoke", func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		var id string
		if err := json.Unmarshal(raw, &id); err != nil {
			return nil, err
		}
		var observed string
		if d, ok := ctx.Deadline(); ok {
			observed = timefmt.Format(d)
		}
		mu.Lock()
		seen[id] = observed
		mu.Unlock()
		return json.RawMessage(`{"accepted":true}`), nil
	})
	var input, output bytes.Buffer
	w := transport.NewWriter(&input)
	if err := w.WriteFrame(transport.InitMessage{Type: transport.TypeInit}); err != nil {
		t.Fatal(err)
	}
	for i, d := range []any{timefmt.Format(time.Unix(1, 0)), timefmt.Format(deadline), nil, "invalid", true} {
		req := map[string]any{"type": "request", "component": "example", "method": "invoke", "params": fmt.Sprint(i), "request_id": fmt.Sprint(i)}
		if d != nil {
			req["deadline"] = d
		}
		if err := w.WriteFrame(req); err != nil {
			t.Fatal(err)
		}
	}
	if err := pluginserver.NewServer("example", "1", nil, registry).Serve(t.Context(), &input, &output); err != nil {
		t.Fatal(err)
	}
	r := transport.NewReader(&output)
	if _, err := r.ReadFrame(); err != nil {
		t.Fatal(err)
	}
	// The wrong field type fails request decoding before it can be correlated.
	wantCodes := map[string]string{"0": transport.ProtocolCodeTimeout, "1": "", "2": "", "3": transport.ProtocolCodeInvalidRequest, "": transport.ProtocolCodeInvalidRequest}
	for range len(wantCodes) {
		frame, err := r.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		var response transport.Response
		if err := json.Unmarshal(frame, &response); err != nil {
			t.Fatal(err)
		}
		id := response.RequestID
		want, ok := wantCodes[id]
		if !ok {
			t.Fatalf("unexpected or duplicate response ID %q", id)
		}
		delete(wantCodes, id)
		if want == "" {
			if response.Error != nil {
				t.Errorf("request %q: %v", id, response.Error)
			}
		} else if response.Error == nil || response.Error.Code != want {
			t.Errorf("request %q: error=%v want %s", id, response.Error, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	bounded, haveBounded := seen["1"]
	legacy, haveLegacy := seen["2"]
	if len(seen) != 2 || !haveBounded || bounded != timefmt.Format(deadline) || !haveLegacy || legacy != "" {
		t.Fatalf("dispatched contexts=%v want bounded and legacy requests", seen)
	}
}

func TestServerWrappedDeadlineError(t *testing.T) {
	t.Parallel()
	registry := pluginserver.NewRegistry()
	registry.Register("example", "invoke", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return nil, fmt.Errorf("operation: %w", context.DeadlineExceeded)
	})
	var input, output bytes.Buffer
	w := transport.NewWriter(&input)
	for _, msg := range []any{transport.InitMessage{Type: transport.TypeInit}, transport.Request{Type: transport.TypeRequest, Component: "example", Method: "invoke", Params: json.RawMessage(`{}`), RequestID: "request"}} {
		if err := w.WriteFrame(msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := pluginserver.NewServer("example", "1", nil, registry).Serve(t.Context(), &input, &output); err != nil {
		t.Fatal(err)
	}
	r := transport.NewReader(&output)
	if _, err := r.ReadFrame(); err != nil {
		t.Fatal(err)
	}
	frame, err := r.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err := json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	if response.Error == nil || response.Error.Code != transport.ProtocolCodeTimeout {
		t.Fatalf("wrapped deadline became %v", response.Error)
	}
}

func TestServerDeadlinePreservesAcceptanceAndTypedErrors(t *testing.T) {
	t.Parallel()
	for _, accepted := range []bool{false, true} {
		t.Run(map[bool]string{false: "conflict", true: "accepted-before-cancellation"}[accepted], func(t *testing.T) {
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			registry := pluginserver.NewRegistry()
			registry.Register("example", "invoke", func(context.Context, json.RawMessage) (json.RawMessage, error) {
				if accepted {
					cancel()
					return json.RawMessage(`{"accepted":true}`), nil
				}
				return nil, fmt.Errorf("specific: %w: %w", &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: "conflict"}, context.DeadlineExceeded)
			})
			var input, output bytes.Buffer
			w := transport.NewWriter(&input)
			for _, msg := range []any{transport.InitMessage{Type: transport.TypeInit}, transport.Request{Type: transport.TypeRequest, Component: "example", Method: "invoke", Params: json.RawMessage(`{}`), RequestID: "request"}} {
				if err := w.WriteFrame(msg); err != nil {
					t.Fatal(err)
				}
			}
			err := pluginserver.NewServer("example", "1", nil, registry).Serve(parent, &input, &output)
			if accepted && err != context.Canceled || !accepted && err != nil {
				t.Fatal(err)
			}
			r := transport.NewReader(&output)
			if _, err := r.ReadFrame(); err != nil {
				t.Fatal(err)
			}
			frame, err := r.ReadFrame()
			if err != nil {
				t.Fatal(err)
			}
			var response transport.Response
			if err := json.Unmarshal(frame, &response); err != nil {
				t.Fatal(err)
			}
			if accepted {
				if response.Error != nil || string(response.Result) != `{"accepted":true}` {
					t.Fatalf("acceptance rewritten: %+v", response)
				}
			} else if response.Error == nil || response.Error.Code != transport.ProtocolCodeConflict {
				t.Fatalf("specific error rewritten: %v", response.Error)
			}
		})
	}
}
