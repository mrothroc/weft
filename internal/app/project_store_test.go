package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp"
)

func TestProjectlessStoreAdmission(t *testing.T) {
	home, cwd, cache := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "bundles")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", cache)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtimeDir)
	t.Chdir(cwd)
	resolved := &config.ResolvedConfig{Config: &config.Config{}, Scope: config.ScopeUser}
	blocked := mcp.NoProjectStoreError(true, "Initialize the provider directory.")
	ctx := WithNoProjectStore(t.Context(), mcp.NoProjectStoreError(true),
		mcp.RefuseProjectTool(gomcp.NewTool("fixture_route"), blocked),
		mcp.RefuseProjectTool(gomcp.NewTool("auth"), blocked))
	a, err := NewWithContext(ctx, "", "", resolved, nil, "", "", capability.New(), false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	// Close before the test context is canceled at the start of cleanup.
	defer func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}()
	if a.componentRouter.HasStorageProvider() {
		t.Fatal("projectless boot activated storage")
	}
	tools := make(map[string]mcp.Tool)
	for _, tool := range a.MCPTools() {
		tools[tool.Definition().Name] = tool
	}
	for _, call := range []struct {
		tool, action string
		refused      bool
	}{
		{tool: "projects", action: "list", refused: true},
		{tool: "fixture_route", action: "list", refused: true},
		{tool: "projects", action: "create", refused: true},
		{tool: "quest", action: "list", refused: true},
		{tool: "daemon", action: "queue", refused: true},
		{tool: "config", action: "set", refused: true},
		{tool: "config", action: "list"},
		{tool: "auth", action: "status"},
		{tool: "docs", action: "list"},
	} {
		tool := tools[call.tool]
		if tool == nil {
			t.Errorf("missing tool %q", call.tool)
			continue
		}
		var request gomcp.CallToolRequest
		request.Params.Arguments = map[string]any{"action": call.action}
		if call.tool == "config" && call.action == "set" {
			request.Params.Arguments["key"] = "export.enabled"
			request.Params.Arguments["value"] = true
			request.Params.Arguments["scope"] = "project"
		}
		if call.tool == "projects" && call.action == "create" {
			request.Params.Arguments["name"] = "refused"
		}
		result, err := tool.Handle(ctx, request)
		if err != nil || result == nil || result.IsError != call.refused {
			t.Errorf("%s %s: error=%v result=%+v", call.tool, call.action, err, result)
			continue
		}
		if call.refused {
			if len(result.Content) != 1 {
				t.Errorf("%s %s: unexpected refusal content %+v", call.tool, call.action, result.Content)
				continue
			}
			text, ok := result.Content[0].(gomcp.TextContent)
			if !ok || !strings.Contains(text.Text, "NO_PROJECT_STORE") || !strings.Contains(text.Text, "Remove WEFT_DB") {
				t.Errorf("%s %s: unexpected refusal %+v", call.tool, call.action, result)
			}
			if call.tool == "fixture_route" && !strings.Contains(text.Text, "Initialize the provider directory.") {
				t.Errorf("project-only route lost its guidance: %s", text.Text)
			}
		}
		t.Logf("%s %s refused=%t", call.tool, call.action, result.IsError)
	}
	for _, path := range []string{filepath.Join(home, ".weft"), filepath.Join(cwd, ".weft"), cache} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("projectless boot created %s or could not prove absence: %v", path, err)
		}
	}
}
