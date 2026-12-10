package docs

import (
	"strings"
	"testing"
)

const pluginEnvTransportTopic = "plugin-environment-and-transport"

func TestCoreTopic_PluginEnvTransport_Registered(t *testing.T) {
	all := Topics()
	found := false
	for _, topic := range all {
		if topic.Name == pluginEnvTransportTopic {
			found = true
			if topic.Description == "" {
				t.Errorf("topic %q has empty description", pluginEnvTransportTopic)
			}
			break
		}
	}
	if !found {
		t.Errorf("topic %q not registered in coreTopics", pluginEnvTransportTopic)
	}
}

func TestCoreTopic_PluginEnvTransport_HasContent(t *testing.T) {
	content, ok := Get(pluginEnvTransportTopic, "")
	if !ok {
		t.Fatalf("Get(%q) returned not-found", pluginEnvTransportTopic)
	}
	if len(content) <= 1000 {
		t.Errorf("content suspiciously short: %d bytes", len(content))
	}
}

func TestCoreTopic_PluginEnvTransport_ContainsExpectedAnchors(t *testing.T) {
	content, ok := Get(pluginEnvTransportTopic, "")
	if !ok {
		t.Fatalf("Get(%q) returned not-found", pluginEnvTransportTopic)
	}

	// These anchors are sourced directly from the implementation:
	// internal/plugin/plugin_env.go, internal/plugin/heartbeat.go,
	// core/plugin/transport/heartbeat.go, core/plugin/transport/handshake.go,
	// internal/plugin/transport_stdio_lifecycle.go.
	anchors := []string{
		// Neutral env keys (NeutralEnvKeys in plugin_env.go)
		"WEFT_PROJECT_ROOT",
		"WEFT_DB",
		"WEFT_PLUGIN_CONFIG",
		"WEFT_WORKSPACE",
		"attach time",
		"daemon restart",
		"no caller cwd",
		// Credential contract
		"consumes_credentials",
		// Heartbeat env overrides and defaults
		"WEFT_HEARTBEAT_INTERVAL",
		"WEFT_HEARTBEAT_MAX_MISSES",
		// Heartbeat method name (MethodPing in core/plugin/transport/heartbeat.go)
		"plugin.ping",
		// Heartbeat defaults
		"10s",
		"5s",
		"100ms",
		"60s",
		// Handshake timeout (DefaultHandshakeTimeout)
		"10 seconds",
		// Shutdown timeout (DefaultShutdownTimeout)
		"5 seconds",
		// Protocol version (ProtocolVersion)
		`"1.0"`,
		// Stderr capture limit (maxCapturedStderrBytes = 64 KB)
		"64 KB",
		// Slog field names from heartbeat.go
		"source=",
		// Lifecycle invariants
		"idle-only restart",
		// init_response
		"init_response",
	}
	lower := strings.ToLower(content)
	for _, anchor := range anchors {
		needle := strings.ToLower(anchor)
		if !strings.Contains(lower, needle) {
			t.Errorf("missing anchor %q in %s.md", anchor, pluginEnvTransportTopic)
		}
	}
}

func TestNeutralEnvironmentKeysShareMarkdownTable(t *testing.T) {
	content, ok := Get(pluginEnvTransportTopic, "")
	if !ok {
		t.Fatal("missing env topic")
	}
	for _, block := range strings.Split(content, "\n\n") {
		if !strings.Contains(block, "| `WEFT_PROJECT_ROOT` |") {
			continue
		}
		for _, key := range []string{"WEFT_PROJECT_ROOT", "WEFT_DB", "WEFT_PLUGIN_CONFIG", "WEFT_WORKSPACE"} {
			if !strings.Contains(block, "| `"+key+"` |") {
				t.Errorf("%s is outside the neutral keys table", key)
			}
		}
		return
	}
	t.Fatal("missing neutral keys table")
}
