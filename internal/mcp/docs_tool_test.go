package mcp_test

import (
	"context"
	"os"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/mcp"
)

func TestDocsTool_List(t *testing.T) {
	tool := mcp.NewDocsTool("")
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "list"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %v", result.Content)
	}

	text := result.Content[0].(gomcp.TextContent).Text
	// Core platform topics (always present).
	for _, topic := range []string{
		"platform-overview", "custom-workflows", "gate-authoring", "executor-adapters",
	} {
		if !strings.Contains(text, topic) {
			t.Errorf("list output missing core topic %q", topic)
		}
	}
}

func TestDocsTool_Get(t *testing.T) {
	tool := mcp.NewDocsTool("")
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "get", "topic": "platform-overview"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %v", result.Content)
	}

	text := result.Content[0].(gomcp.TextContent).Text
	if text == "" {
		t.Error("expected non-empty content for platform-overview topic")
	}
}

func TestDocsTool_Get_CustomWorkflows(t *testing.T) {
	tool := mcp.NewDocsTool("")
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "get", "topic": "custom-workflows"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %v", result.Content)
	}

	text := result.Content[0].(gomcp.TextContent).Text
	if !strings.Contains(text, "Custom Workflows") {
		t.Errorf("expected custom-workflows content, got: %s", text[:100])
	}
}

func TestDocsTool_Get_UnknownTopic(t *testing.T) {
	tool := mcp.NewDocsTool("")
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "get", "topic": "nonexistent"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error for unknown topic")
	}
}

func TestDocsTool_Get_Override(t *testing.T) {
	overrideDir := t.TempDir()
	if err := os.WriteFile(overrideDir+"/platform-overview.md", []byte("# Custom Override"), 0644); err != nil {
		t.Fatal(err)
	}

	tool := mcp.NewDocsTool(overrideDir)
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "get", "topic": "platform-overview"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %v", result.Content)
	}

	text := result.Content[0].(gomcp.TextContent).Text
	if !strings.Contains(text, "Custom Override") {
		t.Errorf("expected override content, got: %s", text)
	}
}

func TestDocsTool_Get_PluginDoc(t *testing.T) {
	tool := mcp.NewDocsTool("")
	tool.AddPluginDocs([]mcp.PluginDoc{
		{PluginName: "test-plugin", Topic: "test-topic", Description: "A test", Content: "# Test Content"},
	})

	// Qualified name.
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "get", "topic": "test-plugin:test-topic"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %v", result.Content)
	}
	text := result.Content[0].(gomcp.TextContent).Text
	if !strings.Contains(text, "Test Content") {
		t.Errorf("expected plugin doc content, got: %s", text)
	}

	// Bare name also works.
	req.Params.Arguments = map[string]any{"action": "get", "topic": "test-topic"}
	result, err = tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error on bare name: %v", result.Content)
	}
}

// TestDocsTool_Get_QualifiedPluginDocRereadsLiveFile locks in the qualified
// plugin:topic path. Unlike a bare topic, a qualified name cannot resolve via
// docs.GetExcluding and therefore exercises DocsTool's PluginDoc fallback.
func TestDocsTool_Get_QualifiedPluginDocRereadsLiveFile(t *testing.T) {
	const (
		initial = "# Initial qualified content"
		updated = "# Updated qualified content"
	)
	path := t.TempDir() + "/qualified-topic.md"
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}

	tool := mcp.NewDocsTool("")
	tool.AddPluginDocs([]mcp.PluginDoc{{
		PluginName: "live-qualified-plugin",
		Topic:      "live-qualified-topic",
		Content:    "registration snapshot",
		Path:       path,
		ReadFile:   os.ReadFile,
	}})
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{
		"action": "get",
		"topic":  "live-qualified-plugin:live-qualified-topic",
	}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("first qualified get returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("first qualified get returned tool error: %v", result.Content)
	}
	if got := result.Content[0].(gomcp.TextContent).Text; got != initial {
		t.Fatalf("first qualified get = %q, want live body %q", got, initial)
	}

	if err := os.WriteFile(path, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	result, err = tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("second qualified get returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("second qualified get returned tool error: %v", result.Content)
	}
	if got := result.Content[0].(gomcp.TextContent).Text; got != updated {
		t.Errorf("second qualified get = %q, want rewritten body %q", got, updated)
	}
}

// TestDocsTool_Get_QualifiedPluginDocFallsBackToSnapshot verifies that a
// failing live source keeps a registered qualified topic available and never
// converts the source failure into a tool error.
func TestDocsTool_Get_QualifiedPluginDocFallsBackToSnapshot(t *testing.T) {
	const snapshot = "# Last known qualified content"
	tool := mcp.NewDocsTool("")
	tool.AddPluginDocs([]mcp.PluginDoc{{
		PluginName: "failing-qualified-plugin",
		Topic:      "failing-qualified-topic",
		Content:    snapshot,
		Path:       "missing.md",
		ReadFile: func(string) ([]byte, error) {
			return nil, os.ErrNotExist
		},
	}})
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{
		"action": "get",
		"topic":  "failing-qualified-plugin:failing-qualified-topic",
	}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("qualified get returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("qualified get returned tool error: %v", result.Content)
	}
	if got := result.Content[0].(gomcp.TextContent).Text; got != snapshot {
		t.Errorf("qualified get = %q, want snapshot %q", got, snapshot)
	}
}

func TestDocsTool_Get_MissingTopic(t *testing.T) {
	tool := mcp.NewDocsTool("")
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "get"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error when topic is missing")
	}
}

func TestDocsTool_Definition(t *testing.T) {
	tool := mcp.NewDocsTool("")
	def := tool.Definition()
	if def.Name != "docs" {
		t.Errorf("expected tool name 'docs', got %q", def.Name)
	}
}

func TestDocsTool_UnknownAction(t *testing.T) {
	tool := mcp.NewDocsTool("")
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "bogus"}

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error for unknown action")
	}
}

func TestDocsTool_Get_ExternalEffectCredentials(t *testing.T) {
	tool := mcp.NewDocsTool("")
	req := gomcp.CallToolRequest{}
	req.Params.Name = "docs"
	req.Params.Arguments = map[string]any{"action": "get", "topic": "executor-adapters"}
	result, err := tool.Handle(t.Context(), req)
	if err != nil || result.IsError {
		t.Fatalf("credential guidance lookup failed: %v", err)
	}
	doc := result.Content[0].(gomcp.TextContent).Text
	for _, phrase := range []string{"remote_baseline_authentication_failed", "remote_baseline_unreadable", "absolute-path helper", "pre-authenticated", "inline", "erase", "shell launcher", "bundled Xcode", "unproven bundled credential setting"} {
		if !strings.Contains(doc, phrase) {
			t.Errorf("missing credential guidance: %q", phrase)
		}
	}
}
