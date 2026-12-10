package docs

import (
	"strings"
	"testing"
)

const interchangeFormatTopic = "interchange-format"

func TestCoreTopic_InterchangeFormat_Registered(t *testing.T) {
	all := Topics()
	found := false
	for _, topic := range all {
		if topic.Name == interchangeFormatTopic {
			found = true
			if topic.Description == "" {
				t.Errorf("topic %q has empty description", interchangeFormatTopic)
			}
			break
		}
	}
	if !found {
		t.Errorf("topic %q not registered in coreTopics", interchangeFormatTopic)
	}
}

func TestCoreTopic_InterchangeFormat_HasContent(t *testing.T) {
	content, ok := Get(interchangeFormatTopic, "")
	if !ok {
		t.Fatalf("Get(%q) returned not-found", interchangeFormatTopic)
	}
	if len(content) <= 1000 {
		t.Errorf("content suspiciously short: %d bytes", len(content))
	}
}

// TestCoreTopic_InterchangeFormat_ContainsExpectedAnchors pins the topic body to
// the real interchange format. These anchors are sourced directly from
// pkg/syncinterchange/format.go (the Version const, the entity-type strings, the
// envelope JSON keys) and the export/import commands so the topic cannot drift
// from the implementation without this test failing.
func TestCoreTopic_InterchangeFormat_ContainsExpectedAnchors(t *testing.T) {
	content, ok := Get(interchangeFormatTopic, "")
	if !ok {
		t.Fatalf("Get(%q) returned not-found", interchangeFormatTopic)
	}

	anchors := []string{
		// Version const (syncinterchange.Version)
		"weft.interchange/v1",
		// The two domain-neutral commands
		"weft export",
		"weft import",
		// The defining package
		"pkg/syncinterchange",
		// The 10 portable entity-type strings + 2 dependency-edge kinds
		// (EntityType consts in format.go).
		"project",
		"release",
		"epic",
		"journey",
		"task",
		"design",
		"decision",
		"knowledge",
		"work_log",
		"escalation",
		"task_dependency",
		"release_dependency",
		// Core reference scheme
		"source_id",
		"fresh",
		// The migrate/escape divergence guarantee
		"unsupported",
	}
	lower := strings.ToLower(content)
	for _, anchor := range anchors {
		needle := strings.ToLower(anchor)
		if !strings.Contains(lower, needle) {
			t.Errorf("missing anchor %q in %s.md", anchor, interchangeFormatTopic)
		}
	}
}
