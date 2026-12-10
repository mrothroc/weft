package pluginserver_test

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

func testServerWithDocs(t *testing.T) *pluginserver.Server {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := pluginserver.NewRegistry()
	toolComponents := pluginserver.RegisterPluginHandlers(registry, plugin)
	docsComponents := pluginserver.RegisterDocsSkillsDaemonHandlers(registry)
	components := pluginserver.MergeComponents(toolComponents, docsComponents)
	return pluginserver.NewServer("weft-local", "0.1.0", components, registry)
}

func TestDocsTopicResolution_ReleasePlanning(t *testing.T) {
	t.Parallel()
	resp := requestThroughPlugin(t, "docs", "get", json.RawMessage(`{"topic":"release-planning"}`))

	var result struct {
		Topic   string `json:"topic"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal docs.get result: %v", err)
	}
	if result.Topic != "release-planning" {
		t.Fatalf("topic = %q, want release-planning", result.Topic)
	}
	if result.Content == "" {
		t.Fatal("content is empty")
	}
	if !strings.Contains(result.Content, "WSJF") {
		t.Fatalf("content does not contain WSJF: %.120q", result.Content)
	}
}

func TestDocsTopicResolution_DesignDocuments(t *testing.T) {
	t.Parallel()
	resp := requestThroughPlugin(t, "docs", "get", json.RawMessage(`{"topic":"design-documents"}`))

	var result struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal docs.get result: %v", err)
	}
	if result.Content == "" {
		t.Fatal("content is empty")
	}
}

func TestDocsTopicResolution_AgentSupervision(t *testing.T) {
	t.Parallel()
	resp := requestThroughPlugin(t, "docs", "get", json.RawMessage(`{"topic":"agent-supervision"}`))

	var result struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal docs.get result: %v", err)
	}
	if result.Content == "" {
		t.Fatal("content is empty")
	}
}

// TestDocsTopicResolution_SharedSDLCTopics asserts that every shared SDLC topic
// — whose body lives in the shared sdlc-contract module — resolves to a
// non-empty body through the live docs component. This is the plugin-side proof
// that the source move did not break docs.get. Driving the list off
// sdlccontract.DocNames() keeps the coverage in lockstep with the shared set.
func TestDocsTopicResolution_SharedSDLCTopics(t *testing.T) {
	t.Parallel()
	for _, topic := range sdlccontract.DocNames() {
		t.Run(topic, func(t *testing.T) {
			resp := requestThroughPlugin(t, "docs", "get", json.RawMessage(`{"topic":"`+topic+`"}`))
			var result struct {
				Topic   string `json:"topic"`
				Content string `json:"content"`
			}
			if err := json.Unmarshal(resp.Result, &result); err != nil {
				t.Fatalf("Unmarshal docs.get result: %v", err)
			}
			if result.Topic != topic {
				t.Fatalf("topic = %q, want %q", result.Topic, topic)
			}
			if result.Content == "" {
				t.Fatalf("content for %q is empty", topic)
			}
		})
	}
}

func TestSkillsListNonEmpty(t *testing.T) {
	t.Parallel()
	resp := requestThroughPlugin(t, "skills", "list", json.RawMessage(`{}`))

	var skills []struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &skills); err != nil {
		t.Fatalf("Unmarshal skills.list result: %v", err)
	}
	if len(skills) == 0 {
		t.Fatal("skills list is empty")
	}
	// Check that "sdlc" is present in the returned skill bundle (order-independent).
	found := false
	for _, s := range skills {
		if s.Name == "sdlc" {
			found = true
			break
		}
	}
	if !found {
		names := make([]string, len(skills))
		for i, s := range skills {
			names[i] = s.Name
		}
		t.Fatalf("skill 'sdlc' not found in list: %v", names)
	}
}

func TestDaemonHookListQueue_FiresThroughPlugin(t *testing.T) {
	t.Parallel()
	resp := requestThroughPlugin(t, "daemon", "list_queue", json.RawMessage(`{}`))

	var result map[string]string
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal daemon.list_queue result: %v", err)
	}
	if result["source"] != "weft-local" {
		t.Fatalf("source = %q, want weft-local", result["source"])
	}
}

func requestThroughPlugin(t *testing.T, component, method string, params json.RawMessage) transport.Response {
	t.Helper()
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	server := testServerWithDocs(t)

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Serve(context.Background(), pluginIn, pluginOut)
	}()

	hostWriter := transport.NewWriter(hostOut)
	hostReader := transport.NewReader(hostIn)

	if err := hostWriter.WriteFrame(transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}); err != nil {
		t.Fatalf("WriteFrame init: %v", err)
	}
	if _, err := hostReader.ReadFrame(); err != nil {
		t.Fatalf("ReadFrame init response: %v", err)
	}

	requestID := "req-" + component + "-" + method
	if err := hostWriter.WriteFrame(transport.Request{
		Type:      transport.TypeRequest,
		Component: component,
		Method:    method,
		Params:    params,
		RequestID: requestID,
	}); err != nil {
		t.Fatalf("WriteFrame %s.%s: %v", component, method, err)
	}

	frame, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame %s.%s: %v", component, method, err)
	}
	var resp transport.Response
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal Response: %v", err)
	}
	if resp.RequestID != requestID {
		t.Fatalf("RequestID = %q, want %q", resp.RequestID, requestID)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}

	if err := hostWriter.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown}); err != nil {
		t.Fatalf("WriteFrame shutdown: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Serve error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not shut down")
	}

	return resp
}
