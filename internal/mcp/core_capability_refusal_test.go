package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

type componentCallTransport struct{ router *plugin.ComponentRouter }

func (t componentCallTransport) Send(ctx context.Context, r *plugin.Request) (*plugin.Response, error) {
	return t.router.RouteComponent(ctx, r.Component, r)
}
func (componentCallTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (componentCallTransport) Close() error { return nil }

func TestStorageAbsentToolCallTypedRefusal(t *testing.T) {
	router := plugin.NewComponentRouter(plugin.NewPluginManager())
	tool := NewPluginProxyTool("tasks", "", nil, componentCallTransport{router}, "storage", 0)
	result, err := tool.Handle(t.Context(), callToolRequest("tasks", "list"))
	if err != nil || result == nil || !result.IsError {
		t.Fatalf("call did not refuse: %+v %v", result, err)
	}
	var body struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	}
	text := result.Content[0].(gomcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "CAPABILITY_UNAVAILABLE" || body.Details["missing_capability"] != "storage" {
		t.Fatal("refusal lost type/capability:", text)
	}
}

func TestMissingVocabularyDiagnosticAndRefusal(t *testing.T) {
	capabilityGatingManifestMu.Lock()
	priorReady, priorCache, priorMissing := capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing
	capabilityGatingManifestReady = false
	capabilityGatingManifestMu.Unlock()
	t.Cleanup(func() {
		capabilityGatingManifestMu.Lock()
		capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing = priorReady, priorCache, priorMissing
		capabilityGatingManifestMu.Unlock()
	})
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	InitCapabilityGatingManifest(nil)
	InitCapabilityGatingManifest(nil)
	if strings.Count(logs.String(), "plugin vocabulary unavailable") != 1 || !strings.Contains(logs.String(), "bundle.metadata.action_capabilities") {
		t.Fatal("missing one explicit startup diagnostic:", logs.String())
	}
	var refusal *plugin.ProtocolError
	if err := CheckGateWithRegistry(mockTool{name: "fixture_plugin"}, "read", capability.New()); !errors.As(err, &refusal) || refusal.Details["missing_capability"] != "plugin_vocabulary" {
		t.Fatalf("missing typed vocabulary refusal: %v", err)
	}
	if err := CheckGateWithRegistry(&DaemonTool{}, "enqueue", capability.New()); err != nil {
		t.Fatal("core action lost:", err)
	}
	core := NewPluginProxyTool("fixture_core", "", nil, nil, "", 0, WithCoreOwnedTool())
	calls := 0
	handler := wrapToolHandlerWithActionCapabilityGate(core, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		calls++
		return gomcp.NewToolResultText("core operation"), nil
	}, capability.New())
	if result, err := handler(t.Context(), callToolRequest("fixture_core", "read")); err != nil || result.IsError || calls != 1 {
		t.Fatal("core-owned proxy required plugin metadata")
	}
	if err := ValidatePluginVocabulary(nil, true); !errors.As(err, &refusal) {
		t.Fatal("plugin-enabled boot did not fail closed:", err)
	}
	if err := ValidatePluginVocabulary(nil, false); err != nil {
		t.Fatal(err)
	}
}

type absentVocabularyNotifier struct{}

func (absentVocabularyNotifier) PluginVocabulary() *plugin.PluginVocabularyMetadata { return nil }
func (absentVocabularyNotifier) OnToolsChanged(func()) func()                       { return func() {} }

func TestPluginEnabledMCPStartupMissingVocabularyFailsClosed(t *testing.T) {
	source := func() []Tool { return []Tool{NewPluginProxyTool("fixture_plugin", "", nil, nil, "", 0)} }
	err := runMCPServer(t.Context(), "fixture", source, capability.New(), absentVocabularyNotifier{})
	var refusal *plugin.ProtocolError
	if !errors.As(err, &refusal) || refusal.Details["missing_capability"] != "plugin_vocabulary" {
		t.Fatalf("active plugin startup silently degraded: %v", err)
	}
}

type noStorage struct{}

func (noStorage) HasStorageProvider() bool { return false }

func TestStorageLessMCPKnownToolCallRefusesWithoutAdvertising(t *testing.T) {
	source, filter := absentStorageTools(func() []Tool { return nil }, noStorage{}, &plugin.PluginVocabularyMetadata{DegradedToolNames: []string{"tasks"}})
	s := server.NewMCPServer("fixture", "fixture", server.WithToolCapabilities(true), server.WithToolFilter(filter))
	for _, tool := range source() {
		s.AddTool(tool.Definition(), tool.Handle)
	}
	response := s.HandleMessage(t.Context(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tasks","arguments":{"action":"list"}}}`))
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "CAPABILITY_UNAVAILABLE") || !strings.Contains(string(data), "missing_capability") || !strings.Contains(string(data), "storage") {
		t.Fatal("unknown-tool call lost typed missing storage refusal:", string(data))
	}
	response = s.HandleMessage(t.Context(), json.RawMessage(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	data, err = json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"name":"tasks"`) {
		t.Fatal("unavailable domain tool advertised:", string(data))
	}
}

func TestLazyVocabularyRefusesPluginAction(t *testing.T) {
	capabilityGatingManifestMu.Lock()
	ready, cache, missing := capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing
	capabilityGatingManifestReady = false
	capabilityGatingManifestCache = nil
	capabilityVocabularyMissing = false
	capabilityGatingManifestMu.Unlock()
	t.Cleanup(func() {
		capabilityGatingManifestMu.Lock()
		capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing = ready, cache, missing
		capabilityGatingManifestMu.Unlock()
	})
	var refusal *plugin.ProtocolError
	if err := CheckGateWithRegistry(mockTool{name: "fixture_plugin"}, "read", capability.New()); !errors.As(err, &refusal) || refusal.Details["missing_capability"] != "plugin_vocabulary" {
		t.Fatalf("lazy initialization authorized missing vocabulary: %v", err)
	}
}

func TestCoreOwnershipLookupDoesNotAllocate(t *testing.T) {
	tool := &captureTool{name: "daemon"}
	if !coreOwnedTool(tool) {
		t.Fatal("core positive control missing")
	}
	if n := testing.AllocsPerRun(20, func() {
		if !coreOwnedTool(tool) {
			panic("lost core tool")
		}
	}); n != 0 {
		t.Fatalf("core lookup rebuilds manifest: allocations=%v", n)
	}
}

type storagePresent struct{}

func (storagePresent) HasStorageProvider() bool { return true }
func TestStoragePresentListFilterDoesNotEnumerateSource(t *testing.T) {
	calls := 0
	_, filter := absentStorageTools(func() []Tool { calls++; return nil }, storagePresent{}, &plugin.PluginVocabularyMetadata{})
	tools := []gomcp.Tool{gomcp.NewTool("fixture")}
	got := filter(t.Context(), tools)
	if calls != 0 || len(got) != 1 || &got[0] != &tools[0] {
		t.Fatalf("storage-present filter rebuilt catalog: calls=%d tools=%v", calls, got)
	}
}

func TestLazyVocabularyKeepsCoreOwnedProxy(t *testing.T) {
	capabilityGatingManifestMu.Lock()
	ready, cache, missing := capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing
	capabilityGatingManifestReady = false
	capabilityGatingManifestCache = nil
	capabilityVocabularyMissing = false
	capabilityGatingManifestMu.Unlock()
	t.Cleanup(func() {
		capabilityGatingManifestMu.Lock()
		capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing = ready, cache, missing
		capabilityGatingManifestMu.Unlock()
	})
	tool := NewPluginProxyTool("fixture_core", "", nil, nil, "", 0, WithCoreOwnedTool())
	calls := 0
	handle := wrapToolHandlerWithActionCapabilityGate(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		calls++
		return gomcp.NewToolResultText("core positive control"), nil
	}, capability.New())
	result, err := handle(t.Context(), callToolRequest("fixture_core", "read"))
	if err != nil || result.IsError || calls != 1 {
		t.Fatalf("lazy vocabulary blocked core proxy: result=%+v calls=%d err=%v", result, calls, err)
	}
}
