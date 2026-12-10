package transport

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestPingRequestMarshalsToEmptyObject(t *testing.T) {
	data, err := json.Marshal(PingRequest{})
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	if string(data) != "{}" {
		t.Fatalf("json.Marshal() = %s, want {}", data)
	}
}

func TestPingResponseRoundTrip(t *testing.T) {
	original := NewPingResponse(time.Now())
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var got PingResponse
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if _, err := time.Parse(time.RFC3339Nano, got.Timestamp); err != nil {
		t.Fatalf("time.Parse() error = %v", err)
	}
}

func TestPingResponseDeterministic(t *testing.T) {
	now := time.Date(2026, 6, 4, 12, 34, 56, 789000000, time.UTC)
	got := NewPingResponse(now)
	want := "2026-06-04T12:34:56.789Z"
	if got.Timestamp != want {
		t.Fatalf("Timestamp = %q, want %q", got.Timestamp, want)
	}
}

func TestPingConstants(t *testing.T) {
	if MethodPing != "plugin.ping" {
		t.Fatalf("MethodPing = %q, want plugin.ping", MethodPing)
	}
	if DefaultPingInterval != 10*time.Second {
		t.Fatalf("DefaultPingInterval = %s, want %s", DefaultPingInterval, 10*time.Second)
	}
	if DefaultPingTimeout != 5*time.Second {
		t.Fatalf("DefaultPingTimeout = %s, want %s", DefaultPingTimeout, 5*time.Second)
	}
}

func TestPingTimeoutBoundary(t *testing.T) {
	dispatcher := slowDispatcher{delay: DefaultPingTimeout + 100*time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := dispatcher.HandleRequest(ctx, "ping-1", "plugin", MethodPing, json.RawMessage("{}"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("HandleRequest() error = %v, want %v", err, context.DeadlineExceeded)
	}
}

type slowDispatcher struct {
	delay time.Duration
}

func (d slowDispatcher) HandleRequest(ctx context.Context, requestID, component, method string, params json.RawMessage) (json.RawMessage, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(d.delay):
		return nil, nil
	}
}
