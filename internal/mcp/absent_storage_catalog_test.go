package mcp

import (
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"testing"
	"wefthq.dev/weft/internal/plugin"
)

func TestAbsentStorageToolsNilSource(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("nil tool source panicked: %v", p)
		}
	}()
	enriched, filter := absentStorageTools(nil, noStorage{}, &plugin.PluginVocabularyMetadata{DegradedToolNames: []string{"fixture"}})
	tools := enriched()
	if len(tools) != 1 {
		t.Fatalf("missing refusal tool: %v", tools)
	}
	result, err := tools[0].Handle(t.Context(), gomcp.CallToolRequest{})
	if err != nil || !result.IsError {
		t.Fatalf("missing typed refusal: %+v %v", result, err)
	}
	if got := filter(t.Context(), []gomcp.Tool{gomcp.NewTool("fixture")}); len(got) != 0 {
		t.Fatal("nil source advertises unavailable tool")
	}
}
func TestAbsentStorageToolsTracksChangingCatalog(t *testing.T) {
	var live []Tool
	enriched, filter := absentStorageTools(func() []Tool { return live }, noStorage{}, &plugin.PluginVocabularyMetadata{DegradedToolNames: []string{"fixture"}})
	listed := []gomcp.Tool{gomcp.NewTool("fixture")}
	if len(filter(t.Context(), listed)) != 0 || len(enriched()) != 1 {
		t.Fatal("absent source was not hidden with refusal retained")
	}
	live = []Tool{absentStorageTool{name: "fixture"}}
	if len(filter(t.Context(), listed)) != 1 || len(enriched()) != 1 {
		t.Fatal("catalog addition did not update listing")
	}
	live = nil
	if len(filter(t.Context(), listed)) != 0 {
		t.Fatal("catalog removal left stale discovery")
	}
}
