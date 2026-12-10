package mcp

import (
	"context"
	"embed"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/mcp/docs"
)

//go:embed docs/platform-overview.md
var surfaceEmbed embed.FS

func TestDocsToolSurfaceReads(t *testing.T) {
	const source = `{{invoke "probe" "create" "project_id" "\"<id>\"" "title" "\"X\""}}`
	const want = `probe action=create project_id="<id>" title="X"`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "surface-override.md"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	docs.RegisterPluginTopicWithSource("surface-fixture", "surface-live", "fixture", "stale", "live.md", func(string) ([]byte, error) { return []byte(source), nil })
	docs.RegisterPluginTopicWithContent("surface-fixture", "surface-snapshot", "fixture", source)
	docs.RegisterPluginTopicWithSource("surface-fixture", "surface-fallback", "fixture", source, "gone.md", func(string) ([]byte, error) { return nil, errors.New("removed") })
	tool := NewDocsTool(dir)
	tool.AddPluginDocs([]PluginDoc{{PluginName: "surface-fixture", Topic: "qualified", Content: source}})
	for _, topic := range []string{"surface-override", "surface-live", "surface-snapshot", "surface-fallback", "surface-fixture:qualified"} {
		req := gomcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{"action": "get", "topic": topic}
		result, err := tool.Handle(context.Background(), req)
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %+v", topic, err, result)
		}
		got := result.Content[0].(gomcp.TextContent).Text
		if got != want {
			t.Fatalf("%s: MCP got %q want %q", topic, got, want)
		}
	}
}

func TestDocsToolShippedSurfaceReads(t *testing.T) {
	paths, err := filepath.Glob("../plugin/bundled/staged/weft-local/docs/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("staged inventory: %v", err)
	}
	tool := NewDocsTool("")
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		topic := strings.TrimSuffix(filepath.Base(path), ".md")
		tool.AddPluginDocs([]PluginDoc{{PluginName: "shipped-surface", Topic: topic, Content: string(data)}})
		req := gomcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{"action": "get", "topic": "shipped-surface:" + topic}
		result, err := tool.Handle(context.Background(), req)
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %+v", topic, err, result)
		}
		got := result.Content[0].(gomcp.TextContent).Text
		if strings.Contains(got, "{{invoke") {
			t.Fatalf("%s: raw markup served to MCP", topic)
		}
		cli, err := docs.Render(topic, string(data), docs.CLI)
		if err != nil {
			t.Fatal(err)
		}
		if topic == "release-planning" {
			for _, text := range []string{`tasks action=create project_id="<project_id>"`, `releases action=review_train train_label="train:platform-v2"`} {
				if !strings.Contains(got, text) {
					t.Fatalf("MCP missing %q", text)
				}
			}
			if !strings.Contains(cli, `weft tasks create --project-id '<project_id>'`) {
				t.Fatal("shipped CLI rendering missing create")
			}
			t.Logf("staged source: %s", strings.Split(string(data), "\n")[80])
			for _, body := range []string{got, cli} {
				for _, line := range strings.Split(body, "\n") {
					if strings.HasPrefix(line, "tasks action=create") || strings.HasPrefix(line, "weft tasks create") {
						t.Log(line)
					}
				}
			}
		}
	}
	docs.RegisterPluginTopicsFor("surface-embed", []docs.Topic{{Name: "surface-embed", Description: "fixture"}}, surfaceEmbed, []string{"docs/platform-overview.md"})
	// Both core and plugin embed paths render through actual MCP reads.
	for _, topic := range []string{"platform-overview", "surface-embed"} {
		req := gomcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{"action": "get", "topic": topic}
		result, err := tool.Handle(context.Background(), req)
		if err != nil || result.IsError {
			t.Fatalf("core: %v %+v", err, result)
		}
		got := result.Content[0].(gomcp.TextContent).Text
		if !strings.Contains(got, "docs action=get topic=custom-workflows") || strings.Contains(got, "{{invoke") {
			t.Fatalf("core MCP rendering: %s", got)
		}
	}
}
