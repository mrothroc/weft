package mcp

import (
	"context"
	"strings"
	"sync"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

// coreGateResetGlobals clears the manifest cache so a test can seed its own
// posture, restoring the previous globals on cleanup.
func coreGateResetGlobals(t *testing.T) {
	t.Helper()
	capabilityGatingManifestMu.Lock()
	priorReady, priorCache, priorMissing := capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing
	capabilityGatingManifestReady = false
	capabilityGatingManifestMu.Unlock()
	t.Cleanup(func() {
		capabilityGatingManifestMu.Lock()
		capabilityGatingManifestReady, capabilityGatingManifestCache, capabilityVocabularyMissing = priorReady, priorCache, priorMissing
		capabilityGatingManifestMu.Unlock()
	})
}

// recordingTransport records that a plugin request reached the plugin boundary.
type recordingTransport struct {
	mu   sync.Mutex
	sent []string
}

func (r *recordingTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	r.mu.Lock()
	r.sent = append(r.sent, req.Component)
	r.mu.Unlock()
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: []byte(`{"ok":true}`)}, nil
}
func (r *recordingTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (r *recordingTransport) Close() error { return nil }
func (r *recordingTransport) called() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

// TestReviewConfigActionAllowedWithoutPluginVocabulary pins that the native host
// config tool is core-owned and never refused for a missing plugin vocabulary.
func TestReviewConfigActionAllowedWithoutPluginVocabulary(t *testing.T) {
	coreGateResetGlobals(t)
	InitCapabilityGatingManifest(nil)
	if capabilityGatingManifestMu.TryRLock() {
		missing := capabilityVocabularyMissing
		capabilityGatingManifestMu.RUnlock()
		if !missing {
			t.Fatal("control: manifest was seeded with a vocabulary")
		}
	}

	reg := capability.New()
	tool := &actionGateRecordingTool{name: "config", actions: []string{"get"}}
	if err := CheckGateWithRegistry(tool, "get", reg); err != nil {
		t.Fatalf("core config action refused without vocabulary: %v", err)
	}

	handler := composeToolHandlerDecorators(tool, nil, nil, nil, reg)
	result, err := handler(t.Context(), callToolRequest("config", "get"))
	if err != nil || result == nil || result.IsError || tool.calls != 1 {
		t.Fatalf("config action blocked: result=%+v err=%v calls=%d", result, err, tool.calls)
	}

	// Control: a non-core native tool is still refused without vocabulary.
	if err := CheckGateWithRegistry(mockTool{name: "hybrid"}, "locked", reg); err == nil {
		t.Fatal("control: non-core action admitted without vocabulary")
	}
}

// TestReviewCoreOwnedProxyIgnoresPluginVocabulary pins that a core-owned proxy
// tool is gated only by the core manifest, never by plugin vocabulary.
func TestReviewCoreOwnedProxyIgnoresPluginVocabulary(t *testing.T) {
	installCapabilityGatingManifestForTest(t, BuildCapabilityGatingManifest(&plugin.PluginVocabularyMetadata{
		ActionCapabilities: map[string]string{
			"quest.run":     "quest:admin",
			"hybrid.locked": "hybrid:admin",
		},
	}))
	reg := capability.New()

	transport := &recordingTransport{}
	core := NewPluginProxyTool("quest", "", nil, transport, "tools", 0, WithCoreOwnedTool())
	handler := composeToolHandlerDecorators(core, nil, nil, nil, reg)
	result, err := handler(t.Context(), callToolRequest("quest", "run"))
	if err != nil || result == nil || result.IsError {
		t.Fatalf("core-owned proxy refused: result=%+v err=%v", result, err)
	}
	if transport.called() != 1 {
		t.Fatalf("core-owned action did not reach the plugin boundary: calls=%d", transport.called())
	}

	// Control: a non-core proxy is still gated by plugin vocabulary.
	pluginTransport := &recordingTransport{}
	pluginOwned := NewPluginProxyTool("hybrid", "", nil, pluginTransport, "tools", 0)
	pluginHandler := composeToolHandlerDecorators(pluginOwned, nil, nil, nil, reg)
	blocked, err := pluginHandler(t.Context(), callToolRequest("hybrid", "locked"))
	if err != nil || blocked == nil || !blocked.IsError {
		t.Fatalf("control: plugin-owned action admitted without its capability: result=%+v err=%v", blocked, err)
	}
	if text := blocked.Content[0].(gomcp.TextContent).Text; !strings.Contains(text, "hybrid:admin") {
		t.Fatalf("control refusal lost its capability: %q", text)
	}
	if pluginTransport.called() != 0 {
		t.Fatal("control: refused action reached the plugin boundary")
	}
}

// TestReviewCoreActionAdvertisedDespitePluginVocabulary pins that the
// advertised action enum equals the callable set: plugin vocabulary naming a
// core action never hides it from the tool's schema or visibility.
func TestReviewCoreActionAdvertisedDespitePluginVocabulary(t *testing.T) {
	installCapabilityGatingManifestForTest(t, BuildCapabilityGatingManifest(&plugin.PluginVocabularyMetadata{
		ActionCapabilities: map[string]string{
			"config.set":    "x:cap",
			"hybrid.open":   "",
			"hybrid.locked": "hybrid:admin",
		},
	}))
	reg := capability.New()

	config := &actionGateRecordingTool{name: "config", actions: []string{"get", "set"}}
	if err := CheckGateWithRegistry(config, "set", reg); err != nil {
		t.Fatalf("core action call refused: %v", err)
	}
	if visible := ToolsForCapabilities([]Tool{config}, reg); len(visible) != 1 {
		t.Fatalf("core tool hidden by plugin vocabulary: visible=%d", len(visible))
	}
	if got := extractEnumFromDef(t, FilteredDefinitionByCapabilities(config, reg)); strings.Join(got, ",") != "get,set" {
		t.Fatalf("core action enum = %v, want get,set", got)
	}

	// Control: a non-core tool still answers to plugin vocabulary.
	hybrid := &actionGateRecordingTool{name: "hybrid", actions: []string{"open", "locked"}}
	if visible := ToolsForCapabilities([]Tool{hybrid}, reg); len(visible) != 1 {
		t.Fatalf("control: plugin tool with an available action hidden: visible=%d", len(visible))
	}
	if got := extractEnumFromDef(t, FilteredDefinitionByCapabilities(hybrid, reg)); strings.Join(got, ",") != "open" {
		t.Fatalf("control: plugin action enum = %v, want open", got)
	}
}
