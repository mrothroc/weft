package mcp_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/mcp"
)

func TestDefinitionName(t *testing.T) {
	tool := mcp.NewPluginProxyTool("projects", "Manage projects", map[string]any{"type": "object"}, nil, "tools", 0)
	def := tool.Definition()
	if def.Name != "projects" {
		t.Errorf("Definition().Name = %q, want %q", def.Name, "projects")
	}
}

// refPattern matches any error with a ref ID suffix.
var refPattern = regexp.MustCompile(`\(ref: [0-9a-f]{8}\)$`)

func TestSanitizeError_PassesThroughErrorMessage(t *testing.T) {
	internalErr := errors.New("SQLITE_ERROR: database disk image is malformed")
	result, err := mcp.SanitizeError("projects", internalErr)
	if err != nil {
		t.Fatalf("SanitizeError returned unexpected Go error: %v", err)
	}
	if !result.IsError {
		t.Fatal("SanitizeError should return an error result")
	}
	text := result.Content[0].(gomcp.TextContent).Text
	// Error message must be passed through so the AI agent can act on it.
	if !strings.Contains(text, "SQLITE_ERROR") {
		t.Errorf("expected error message to be passed through, got: %q", text)
	}
	if !refPattern.MatchString(text) {
		t.Errorf("expected ref ID suffix, got: %q", text)
	}
}

func TestSanitizeError_UniqueRefIDs(t *testing.T) {
	refs := make(map[string]bool)
	for i := 0; i < 20; i++ {
		result, _ := mcp.SanitizeError("test", errors.New("err"))
		text := result.Content[0].(gomcp.TextContent).Text
		refs[text] = true
	}
	// With 8 hex chars (32 bits), 20 calls should produce 20 unique refs.
	if len(refs) < 18 {
		t.Errorf("expected mostly unique ref IDs, got %d unique out of 20", len(refs))
	}
}
