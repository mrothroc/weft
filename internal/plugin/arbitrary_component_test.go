package plugin

import (
	"context"
	"encoding/json"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

type recordingComponentTransport struct {
	calls       int
	lastRequest Request
}

func (t *recordingComponentTransport) Send(_ context.Context, req *Request) (*Response, error) {
	t.calls++
	t.lastRequest = *req
	result, _ := json.Marshal(map[string]string{
		"component": req.Component,
		"method":    req.Method,
	})
	return &Response{Type: TypeResponse, Result: result, RequestID: req.RequestID}, nil
}

func (t *recordingComponentTransport) Listen(_ context.Context) <-chan Message {
	ch := make(chan Message)
	close(ch)
	return ch
}

func (t *recordingComponentTransport) Close() error { return nil }

func TestArbitraryComponentEndToEnd_ReconcilesAndRoutes(t *testing.T) {
	manifest, err := ParseManifest([]byte(`
name: telemetry-plugin
version: 1.0.0
transport: stdio
binary: telemetry-plugin
components:
  telemetry:
    enabled: true
    activate_when:
      mode: local
`))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}

	pm := NewPluginManager()
	transport := &recordingComponentTransport{}
	pm.LoadDiscoveredWithTransport(DiscoveredPlugin{
		Manifest: manifest,
		Source:   SourceProject,
	}, transport)

	local := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	if _, err := pm.Reconcile(local); err != nil {
		t.Fatalf("Reconcile(local): %v", err)
	}

	owner, ok := pm.OwnerForComponent("telemetry")
	if !ok {
		t.Fatal("expected telemetry owner after matching reconcile")
	}
	if owner != "telemetry-plugin" {
		t.Fatalf("OwnerForComponent(telemetry) = %q, want telemetry-plugin", owner)
	}
	if got := pm.OwnershipSnapshot()["telemetry"]; got != "telemetry-plugin" {
		t.Fatalf("OwnershipSnapshot()[telemetry] = %q, want telemetry-plugin", got)
	}

	router := NewComponentRouter(pm)
	if !router.HasComponentProvider("telemetry") {
		t.Fatal("expected HasComponentProvider(telemetry)=true")
	}
	resp, err := router.RouteComponent(context.Background(), "telemetry", &Request{Method: "publish", RequestID: "t1"})
	if err != nil {
		t.Fatalf("RouteComponent(telemetry): %v", err)
	}
	if resp.RequestID != "t1" {
		t.Fatalf("response request_id = %q, want t1", resp.RequestID)
	}
	if transport.calls != 1 {
		t.Fatalf("transport calls = %d, want 1", transport.calls)
	}
	if transport.lastRequest.Component != "telemetry" {
		t.Fatalf("transport request component = %q, want telemetry", transport.lastRequest.Component)
	}
	if transport.lastRequest.Method != "publish" {
		t.Fatalf("transport request method = %q, want publish", transport.lastRequest.Method)
	}
	var result map[string]string
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal response result: %v", err)
	}
	if result["component"] != "telemetry" {
		t.Fatalf("response component = %q, want telemetry", result["component"])
	}

	// Mode no longer gates ownership: reconciling under a different snapshot
	// value (the legacy "cloud" mode) leaves the sole enabled provider as
	// owner. Ownership is resolved purely by source precedence, independent of
	// any mode, so the provider keeps the component and stays routeable.
	cloud := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	if _, err := pm.Reconcile(cloud); err != nil {
		t.Fatalf("Reconcile(cloud): %v", err)
	}
	if owner, ok := pm.OwnerForComponent("telemetry"); !ok || owner != "telemetry-plugin" {
		t.Fatalf("telemetry owner after differing-snapshot reconcile = %q (ok=%v), want telemetry-plugin (mode no longer gates)", owner, ok)
	}
	if !router.HasComponentProvider("telemetry") {
		t.Fatal("expected HasComponentProvider(telemetry)=true after differing-snapshot reconcile (mode no longer gates)")
	}
	if active := pm.ActiveComponentsFor("telemetry-plugin"); !active["telemetry"] {
		t.Fatalf("telemetry should remain active after differing-snapshot reconcile: %+v", active)
	}
	if _, err := router.RouteComponent(context.Background(), "telemetry", &Request{Method: "publish", RequestID: "t2"}); err != nil {
		t.Fatalf("RouteComponent(telemetry) after differing-snapshot reconcile: %v", err)
	}
}
