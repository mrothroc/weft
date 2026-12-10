package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

func TestDaemonQueueReadHintAbsent(t *testing.T) {
	tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir()})
	got, err := tool.handleQueue(t.Context())
	if err != nil || !got.IsError || got.Content[0].(gomcp.TextContent).Text != "queue listing unavailable: no queue admin configured" {
		t.Fatalf("refusal: %+v / %v", got, err)
	}
}
func TestDaemonQueueReadHint(t *testing.T) {
	hint := "  opaque {{ invalid ' syntax }}\nmore  "
	tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir(), QueueReadHint: hint})
	got, err := tool.handleQueue(t.Context())
	if err != nil || !got.IsError || got.Content[0].(gomcp.TextContent).Text != "queue listing unavailable: no queue admin configured; "+hint {
		t.Fatalf("hint changed: %+v / %v", got, err)
	}
	for _, action := range []string{"cancel", "requeue"} {
		req := gomcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{"action": action}
		got, err := tool.Handle(t.Context(), req)
		if err != nil || !got.IsError || strings.Contains(got.Content[0].(gomcp.TextContent).Text, hint) {
			t.Fatalf("hint enabled mutation: %+v / %v", got, err)
		}
	}
}
func TestDaemonQueueConfiguredWithoutHint(t *testing.T) {
	f := &fakeInvoke{result: json.RawMessage(`{"tasks":[],"count":0}`)}
	tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir(), QueueAdmin: NewProtocolWorkerQuerier(f.invoke)})
	got, err := tool.handleQueue(t.Context())
	if err != nil || got.IsError || f.gotMethod != daemonMethodQueue {
		t.Fatalf("configured read: %+v / %v", got, err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(got.Content[0].(gomcp.TextContent).Text), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 2 || body["count"] != float64(0) {
		t.Fatalf("changed response: %v", body)
	}
}
