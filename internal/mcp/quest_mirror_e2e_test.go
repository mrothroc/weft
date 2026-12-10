package mcp

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

// fakeCloudQuestTransport records fire requests routed to the cloud quest sink.
type fakeCloudQuestTransport struct {
	mu    sync.Mutex
	last  plugin.Request
	calls int
	done  chan struct{}
}

func (t *fakeCloudQuestTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	t.mu.Lock()
	t.last = *req
	t.calls++
	t.mu.Unlock()
	select {
	case t.done <- struct{}{}:
	default:
	}
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID}, nil
}

func (t *fakeCloudQuestTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (t *fakeCloudQuestTransport) Close() error { return nil }

// TestQuestMirror_EndToEnd_DeliversFireToCloudOwner is the AC #1 verification:
// after a successful mutating quest action through the proxy path, a quest/fire
// event reaches the cloud quest component owner (a fake transport) carrying
// action/title/quest_id/summary/strand_id.
func TestQuestMirror_EndToEnd_DeliversFireToCloudOwner(t *testing.T) {
	// A cloud-style quest plugin owning the quest_events component, which
	// advertises the quest:activity-sink capability (a fire-only event sink,
	// no interactive methods).
	manifest, err := plugin.ParseManifest([]byte(`
name: cloud-quest-sink
version: 1.0.0
transport: stdio
binary: cloud-quest-sink
components:
  quest_events:
    enabled: true
    activate_when:
      mode: cloud
    capabilities:
      - name: quest:activity-sink
        category: quest
        trust: cloud
`))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}

	pm := plugin.NewPluginManager()
	transport := &fakeCloudQuestTransport{done: make(chan struct{}, 1)}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: manifest,
		Source:   plugin.SourceProject,
	}, transport)

	cloud := coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)
	if _, err := pm.Reconcile(cloud); err != nil {
		t.Fatalf("Reconcile(cloud): %v", err)
	}

	router := plugin.NewComponentRouter(pm)
	if _, ok := router.ComponentForCapability("quest:activity-sink"); !ok {
		t.Fatal("expected a cloud quest:activity-sink provider to be active")
	}

	// Wire the full mirror path: an inner proxy-like tool returning a quest
	// result, wrapped by the mirror decorator over a router-backed firer.
	inner := &fakeInnerTool{result: gomcp.NewToolResultText(`{"id":"q-42","name":"Ship CL5","summary":""}`)}
	firer := NewRouterQuestFirer(router)
	mirror := NewQuestMirrorTool(inner, firer, "s-strand-xyz")

	_, err = mirror.Handle(context.Background(), mirrorReq(map[string]any{
		"action": "new",
		"title":  "Ship CL5",
	}))
	if err != nil {
		t.Fatalf("mirror.Handle: %v", err)
	}

	// Fire is async; wait for the transport to receive it.
	select {
	case <-transport.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fire to reach the cloud quest owner")
	}

	transport.mu.Lock()
	last := transport.last
	calls := transport.calls
	transport.mu.Unlock()

	if calls != 1 {
		t.Fatalf("expected exactly 1 fire, got %d", calls)
	}
	if last.Component != "quest_events" {
		t.Fatalf("fire routed to component %q, want quest_events", last.Component)
	}
	if last.Method != "fire" {
		t.Fatalf("fire used method %q, want fire", last.Method)
	}

	var ev QuestEvent
	if err := json.Unmarshal(last.Params, &ev); err != nil {
		t.Fatalf("fire params not a QuestEvent: %v", err)
	}
	if ev.Action != "new" {
		t.Errorf("action = %q, want new", ev.Action)
	}
	if ev.QuestTitle != "Ship CL5" {
		t.Errorf("quest_title = %q, want Ship CL5", ev.QuestTitle)
	}
	if ev.QuestID != "q-42" {
		t.Errorf("quest_id = %q, want q-42", ev.QuestID)
	}
	if ev.StrandID != "s-strand-xyz" {
		t.Errorf("strand_id = %q, want s-strand-xyz", ev.StrandID)
	}
	if ev.Timestamp == "" {
		t.Error("timestamp must be stamped")
	}
}

// TestQuestMirror_EndToEnd_FailedActionDoesNotReachCloud verifies AC #2 across
// the full path: a FAILED mutating action does not deliver any fire.
func TestQuestMirror_EndToEnd_FailedActionDoesNotReachCloud(t *testing.T) {
	manifest, _ := plugin.ParseManifest([]byte(`
name: cloud-quest-sink
version: 1.0.0
transport: stdio
binary: cloud-quest-sink
components:
  quest_events:
    enabled: true
    activate_when:
      mode: cloud
    capabilities:
      - name: quest:activity-sink
        category: quest
        trust: cloud
`))
	pm := plugin.NewPluginManager()
	transport := &fakeCloudQuestTransport{done: make(chan struct{}, 1)}
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceProject}, transport)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(map[string]string{"mode": "cloud"}, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	router := plugin.NewComponentRouter(pm)

	inner := &fakeInnerTool{result: gomcp.NewToolResultError("invalid: title is required")}
	mirror := NewQuestMirrorTool(inner, NewRouterQuestFirer(router), "s-1")

	if _, err := mirror.Handle(context.Background(), mirrorReq(map[string]any{"action": "new"})); err != nil {
		t.Fatalf("Handle: %v", err)
	}

	select {
	case <-transport.done:
		t.Fatal("failed action must not deliver a fire to the cloud owner")
	case <-time.After(300 * time.Millisecond):
	}
}
