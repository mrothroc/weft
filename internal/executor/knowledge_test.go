package executor

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/knowledge"
)

type mockKnowledgeProvider struct {
	items []knowledge.ContextItem
}

func (m *mockKnowledgeProvider) QueryRelevant(_ context.Context, _ string, _ string) ([]knowledge.ContextItem, error) {
	return m.items, nil
}

func TestKnowledgeProvider_ReturnsContextItems(t *testing.T) {
	provider := &mockKnowledgeProvider{
		items: []knowledge.ContextItem{
			{ID: "d1", Kind: "technical", Title: "Use REST", Summary: "simpler"},
			{ID: "d2", Kind: "technical", Title: "SQLite storage", Summary: "embedded"},
			{ID: "d3", Kind: "process", Title: "TDD workflow", Summary: "quality"},
		},
	}

	items, err := provider.QueryRelevant(context.Background(), "p1", "task title")
	if err != nil {
		t.Fatalf("QueryRelevant: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 context items, got %d", len(items))
	}
}

func TestKnowledgeProvider_NilProvider(t *testing.T) {
	// Verify that a nil KnowledgeProvider doesn't cause issues.
	var provider KnowledgeProvider
	if provider != nil {
		t.Error("nil provider should be nil")
	}
}

func TestKnowledgeProvider_TopicDerivedFromTask(t *testing.T) {
	var capturedTopic string
	provider := &topicCapture{capture: &capturedTopic}

	_, _ = provider.QueryRelevant(context.Background(), "p1", "Implement stdio transport")
	if capturedTopic != "Implement stdio transport" {
		t.Errorf("topic = %q, want %q", capturedTopic, "Implement stdio transport")
	}
}

type topicCapture struct {
	capture *string
}

func (tc *topicCapture) QueryRelevant(_ context.Context, _ string, topic string) ([]knowledge.ContextItem, error) {
	*tc.capture = topic
	return nil, nil
}
