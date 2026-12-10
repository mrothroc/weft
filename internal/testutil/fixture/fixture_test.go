package fixture_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/fixture"
)

func TestBuilders(t *testing.T) {
	widget := fixture.NewWidget("w-1", "Alpha", "green")
	if widget.Status != fixture.WidgetStatusPending {
		t.Fatalf("status = %q", widget.Status)
	}
	if fixture.Manifest().Name != fixture.PluginName {
		t.Fatalf("manifest name mismatch")
	}
	if fixture.Bundle().Tools[0].Name != fixture.ToolName {
		t.Fatalf("bundle tool mismatch")
	}
	if fixture.BundleTool().Schema == nil {
		t.Fatalf("bundle tool schema is nil")
	}
	if fixture.Schema()["type"] != "object" {
		t.Fatalf("schema type mismatch")
	}
	if fixture.NewTransport() == nil {
		t.Fatalf("transport is nil")
	}
	if fixture.NewQueueProvider(widget) == nil {
		t.Fatalf("queue is nil")
	}
	if fixture.NewContextProvider() == nil {
		t.Fatalf("context source is nil")
	}
	if fixture.NewWorkflow().Initial != fixture.WidgetStatusPending {
		t.Fatalf("workflow initial mismatch")
	}
}

func TestPluginManagerRoutesWidgetTool(t *testing.T) {
	transport := fixture.NewTransport()
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(fixture.NewDiscoveredPlugin(), transport)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	selected := app.SelectActiveBundleTools(pm)
	var widgets *app.ActiveBundleTool
	for i := range selected {
		if selected[i].Name == fixture.ToolName {
			widgets = &selected[i]
			break
		}
	}
	if widgets == nil {
		t.Fatalf("missing widgets tool")
	}

	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": "list"}
	if _, err := mcp.NewPluginProxyTool(widgets.Name, widgets.Description, widgets.Schema, widgets.Transport, widgets.Component, widgets.Timeout).Handle(context.Background(), req); err != nil {
		t.Fatalf("handle: %v", err)
	}
	last := transport.LastRequest()
	if last == nil {
		t.Fatalf("missing routed request")
	}
	if last.Component != "tools" || last.Method != "handle" {
		t.Fatalf("route = %s/%s", last.Component, last.Method)
	}
	var envelope struct {
		Tool      string         `json:"tool"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(last.Params, &envelope); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if envelope.Tool != fixture.ToolName || envelope.Arguments["action"] != "list" {
		t.Fatalf("envelope = %#v", envelope)
	}
}

func TestQueueLeaseAck(t *testing.T) {
	widget := fixture.NewWidget("w-queue", "Beta", "blue")
	queue := fixture.NewQueueProvider(widget)
	item, err := queue.Lease(context.Background())
	if err != nil {
		t.Fatalf("lease: %v", err)
	}
	if item.Key != widget.ID || item.Widget.ID != widget.ID || item.LeaseToken == "" {
		t.Fatalf("item = %#v", item)
	}
	if err := queue.Ack(context.Background(), item.LeaseToken); err != nil {
		t.Fatalf("ack: %v", err)
	}
	done, ok := queue.Done(widget.ID)
	if !ok || done.Key != widget.ID {
		t.Fatalf("done = %#v, %v", done, ok)
	}
	if _, err := queue.Lease(context.Background()); !errors.Is(err, fixture.ErrNoWork) {
		t.Fatalf("empty lease err = %v", err)
	}
}

func TestContextHydrate(t *testing.T) {
	packet := fixture.ContextPacket{
		Kind:     fixture.EntityKindWidget,
		Subject:  "w-context",
		Evidence: []string{"seen-green"},
		Metadata: map[string]string{"color": "green"},
	}
	provider := fixture.NewContextProvider(packet)
	got, err := provider.Hydrate(context.Background(), "w-context")
	if err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if !reflect.DeepEqual(got, []fixture.ContextPacket{packet}) {
		t.Fatalf("packets = %#v", got)
	}
	got[0].Evidence[0] = "mutated"
	again, err := provider.Hydrate(context.Background(), "w-context")
	if err != nil {
		t.Fatalf("hydrate again: %v", err)
	}
	if again[0].Evidence[0] != "seen-green" {
		t.Fatalf("packet was mutated: %#v", again)
	}
}
