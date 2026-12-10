package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

func TestRequestDeadlineWireCompatibility(t *testing.T) {
	legacy := []byte(`{"type":"request","component":"example","method":"invoke","params":{"value":1},"request_id":"request"}`)
	var oldFrame Request
	if err := json.Unmarshal(legacy, &oldFrame); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(oldFrame)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"deadline"`)) {
		t.Fatal("legacy request acquired a deadline")
	}
	var extended map[string]any
	if err := json.Unmarshal(legacy, &extended); err != nil {
		t.Fatal(err)
	}
	want := timefmt.Format(time.Date(2040, 1, 2, 3, 4, 5, 100000000, time.UTC))
	extended["deadline"] = want
	var frames bytes.Buffer
	if err := NewWriter(&frames).WriteFrame(extended); err != nil {
		t.Fatal(err)
	}
	frame, err := NewReader(&frames).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	// Frozen pre-deadline peer: encoding/json must ignore the additive property.
	var oldPeer struct {
		Type, Component, Method string
		Params                  json.RawMessage
		RequestID               string `json:"request_id"`
	}
	if err := json.Unmarshal(frame, &oldPeer); err != nil {
		t.Fatal(err)
	}
	if oldPeer.Type != TypeRequest || oldPeer.Component != "example" || oldPeer.Method != "invoke" || oldPeer.RequestID != "request" || string(oldPeer.Params) != `{"value":1}` {
		t.Fatalf("old peer lost existing fields: %+v", oldPeer)
	}
	var current Request
	if err := json.Unmarshal(frame, &current); err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip map[string]any
	if err := json.Unmarshal(raw, &roundtrip); err != nil {
		t.Fatal(err)
	}
	if roundtrip["deadline"] != want {
		t.Fatalf("request discarded deadline: got %v want %s", roundtrip["deadline"], want)
	}
}

func TestRequestDeadlineSchema(t *testing.T) {
	schema := readWireSchema(t, schemaConformanceSchemasDir(t), "request.json")
	properties := schemaProperties(t, "request.json", schema)
	property, ok := properties["deadline"].(map[string]any)
	if !ok || property["type"] != "string" {
		t.Fatalf("deadline schema must declare string: %v", properties["deadline"])
	}
	if schemaRequired(t, "request.json", schema)["deadline"] || schemaAdditionalPropertiesOpen(t, "request.json", schema) {
		t.Fatal("deadline must remain optional in a closed schema")
	}
}

func TestRequestContextDeadline(t *testing.T) {
	deadline := time.Now().UTC().Add(time.Hour)
	for _, tc := range []struct {
		name, value string
		invalid     bool
	}{
		{"canonical", timefmt.Format(deadline), false},
		{"empty", "", false},
		{"invalid", "invalid", true},
		{"short-fraction", "2040-01-02T03:04:05.1Z", true},
		{"offset", "2040-01-02T03:04:05.100000000+01:00", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel, err := RequestContext(t.Context(), Request{Deadline: tc.value})
			if tc.invalid {
				var protocol *ProtocolError
				if !errors.As(err, &protocol) || protocol.Code != ProtocolCodeInvalidRequest {
					t.Fatalf("invalid deadline error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer cancel()
			got, ok := ctx.Deadline()
			if ok != (tc.value != "") || ok && !got.Equal(deadline) {
				t.Fatalf("deadline=%s present=%t", got, ok)
			}
		})
	}
	parent, stop := context.WithDeadline(t.Context(), deadline.Add(-time.Minute))
	defer stop()
	ctx, cancel, err := RequestContext(parent, Request{Deadline: timefmt.Format(deadline)})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := parent.Deadline()
	if got, _ := ctx.Deadline(); !got.Equal(want) {
		t.Fatal("earlier parent deadline extended")
	}
	cancel()
	if parent.Err() != nil {
		t.Fatal("child cancellation cancelled parent")
	}
	child, done, err := RequestContext(parent, Request{})
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	stop()
	<-child.Done()
	if !errors.Is(child.Err(), context.Canceled) {
		t.Fatal(child.Err())
	}
	expired, release, err := RequestContext(t.Context(), Request{Deadline: timefmt.Format(time.Unix(1, 0))})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if !errors.Is(expired.Err(), context.DeadlineExceeded) {
		t.Fatalf("past deadline=%v", expired.Err())
	}
}
