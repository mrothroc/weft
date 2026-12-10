package docs

import (
	"strings"
	"testing"
)

const bundledPluginsTopic = "bundled-plugins"

func TestCoreTopic_BundledPlugins_Registered(t *testing.T) {
	all := Topics()
	found := false
	for _, topic := range all {
		if topic.Name == bundledPluginsTopic {
			found = true
			if topic.Description == "" {
				t.Errorf("topic %q has empty description", bundledPluginsTopic)
			}
			break
		}
	}
	if !found {
		t.Errorf("topic %q not registered in coreTopics", bundledPluginsTopic)
	}
}

func TestCoreTopic_BundledPlugins_HasContent(t *testing.T) {
	content, ok := Get(bundledPluginsTopic, "")
	if !ok {
		t.Fatalf("Get(%q) returned not-found", bundledPluginsTopic)
	}
	if len(content) <= 1000 {
		t.Errorf("content suspiciously short: %d bytes", len(content))
	}
}

func TestCoreTopic_BundledPlugins_ContainsExpectedAnchors(t *testing.T) {
	content, ok := Get(bundledPluginsTopic, "")
	if !ok {
		t.Fatalf("Get(%q) returned not-found", bundledPluginsTopic)
	}

	anchors := []string{
		"WEFT_BUNDLED_PLUGIN_CACHE",
		".weft/cache/bundled-plugins-v2",
		"Reclaim the legacy cache",
		"<plugin-name>.lock",
		"cache-hit",
		"cache-miss",
		"stale-artifact-replacement",
		"checksum-failure",
		"cache-override",
		".weft-materialized.json",
		"weft plugin list",
		"make verify-bundled-package",
		"inventory.json",
		"precedence",
		"`project` | 4",
		"`bundled` | 1",
	}
	lower := strings.ToLower(content)
	for _, anchor := range anchors {
		needle := strings.ToLower(anchor)
		if !strings.Contains(lower, needle) {
			t.Errorf("missing anchor %q in bundled-plugins.md", anchor)
		}
	}
}
