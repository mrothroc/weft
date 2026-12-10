package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// sendQuest sends the shared MCP/CLI "handle" envelope through a core quest tool
// transport and returns the response.
func sendQuest(t *testing.T, tool ActiveBundleTool, args map[string]any) (*plugin.Response, error) {
	t.Helper()
	params, _ := json.Marshal(map[string]any{"tool": "quest", "arguments": args})
	return tool.Transport.Send(context.Background(), &plugin.Request{
		Type:      plugin.TypeRequest,
		Component: "tools",
		Method:    "handle",
		Params:    params,
		RequestID: "test",
	})
}

// TestCoreQuestToolWinsDedup verifies a core-owned quest ActiveBundleTool
// (CoreSourceRank) supersedes a bundled (rank 1) weft-local quest entry when
// DedupeActiveBundleToolsByOwnerRank collapses the same-named pair — this is the
// mechanism by which core takes authority for the quest tool on both surfaces.
func TestCoreQuestToolWinsDedup(t *testing.T) {
	bundled := ActiveBundleTool{Name: "quest", OwnerPlugin: "weft-local", SourceRank: 1}
	core := ActiveBundleTool{Name: "quest", OwnerPlugin: "core", SourceRank: CoreSourceRank}

	got := DedupeActiveBundleToolsByOwnerRank([]ActiveBundleTool{bundled, core})
	if len(got) != 1 {
		t.Fatalf("expected 1 surviving quest tool, got %d", len(got))
	}
	if got[0].OwnerPlugin != "core" {
		t.Fatalf("expected core to win dedup, got %q", got[0].OwnerPlugin)
	}
}

// TestResolveCoreQuestDBPath pins the path resolution: quest.db sits beside the
// effective project DB (honoring WEFT_DB), falls back to <root>/.weft/quest.db,
// and is empty when there is no project context.
func TestResolveCoreQuestDBPath(t *testing.T) {
	cases := []struct {
		name        string
		dbPath      string
		projectRoot string
		want        string
	}{
		{"weft_db_set", "/tmp/x/test.db", "/repo", "/tmp/x/quest.db"},
		{"weft_db_wins_over_root", "/tmp/x/test.db", "", "/tmp/x/quest.db"},
		{"root_fallback", "", "/repo", "/repo/.weft/quest.db"},
		{"no_context", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveCoreQuestDBPath(tc.dbPath, tc.projectRoot); got != tc.want {
				t.Fatalf("resolveCoreQuestDBPath(%q,%q) = %q, want %q", tc.dbPath, tc.projectRoot, got, tc.want)
			}
		})
	}
}

// TestBuildCoreQuestBundleTool_RoutesToCore builds the core quest tool and
// exercises its embedded transport end-to-end (the same envelope PluginProxyTool
// and the CLI proxy send for a "tools"-component tool), asserting a real store
// op runs and no stub is returned. The store path is resolved BESIDE the
// effective DB (WEFT_DB), not the cwd.
func TestBuildCoreQuestBundleTool_RoutesToCore(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	tool, backend, err := buildCoreQuestBundleTool(dbPath, filepath.Join(dir, "unused-root"))
	if err != nil {
		t.Fatalf("buildCoreQuestBundleTool: %v", err)
	}
	if backend == nil {
		t.Fatal("expected a non-nil quest backend")
	}
	t.Cleanup(func() { _ = backend.close() })

	if tool.Name != "quest" || tool.SourceRank != CoreSourceRank || tool.Transport == nil {
		t.Fatalf("unexpected core quest tool: %+v", tool)
	}
	if tool.Component != "tools" {
		t.Fatalf("core quest tool must use the tools component, got %q", tool.Component)
	}

	resp, err := sendQuest(t, tool, map[string]any{"action": "new", "title": "focus probe"})
	if err != nil {
		t.Fatalf("transport.Send new: %v", err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %+v", resp.Error)
	}
	var q struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(resp.Result, &q); err != nil {
		t.Fatalf("unmarshal new result: %v", err)
	}
	if q.ID == "" || q.Name != "focus probe" {
		t.Fatalf("expected a real created quest, got %s", resp.Result)
	}

	// quest.db materialized BESIDE the effective DB (dir), not under the
	// project root argument — proving the WEFT_DB-adjacent resolution.
	if _, statErr := os.Stat(filepath.Join(dir, "quest.db")); statErr != nil {
		t.Fatalf("quest.db not materialized beside effective DB: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "unused-root", ".weft", "quest.db")); statErr == nil {
		t.Fatal("quest.db must NOT be created under the projectRoot when a dbPath is set")
	}
}

// TestBuildCoreQuestBundleTool_LazyOpen asserts the store is NOT opened at build
// time — no quest.db file exists until the first quest call.
func TestBuildCoreQuestBundleTool_LazyOpen(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	tool, backend, err := buildCoreQuestBundleTool(dbPath, "")
	if err != nil {
		t.Fatalf("buildCoreQuestBundleTool: %v", err)
	}
	t.Cleanup(func() { _ = backend.close() })

	// Nothing on disk yet: build must not open the store.
	if _, statErr := os.Stat(filepath.Join(dir, "quest.db")); !os.IsNotExist(statErr) {
		t.Fatalf("quest.db must not exist before first call, stat err = %v", statErr)
	}

	// First call opens it.
	if _, err := sendQuest(t, tool, map[string]any{"action": "status"}); err != nil {
		t.Fatalf("status: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "quest.db")); statErr != nil {
		t.Fatalf("quest.db should exist after first call: %v", statErr)
	}
}

// TestBuildCoreQuestBundleTool_NoContextNoop asserts that with neither a dbPath
// nor a project root, no store/tool is registered.
func TestBuildCoreQuestBundleTool_NoContextNoop(t *testing.T) {
	tool, backend, err := buildCoreQuestBundleTool("", "")
	if err != nil {
		t.Fatalf("buildCoreQuestBundleTool(empty): %v", err)
	}
	if backend != nil || tool.Name != "" {
		t.Fatalf("expected no-op for empty context, got tool=%+v backend=%v", tool, backend)
	}
}

// TestCoreQuestErrorMapping asserts the neutral apperrors sentinels map to the
// expected protocol error codes when routed through the embedded transport.
func TestCoreQuestErrorMapping(t *testing.T) {
	dir := t.TempDir()
	tool, backend, err := buildCoreQuestBundleTool(filepath.Join(dir, "test.db"), "")
	if err != nil {
		t.Fatalf("buildCoreQuestBundleTool: %v", err)
	}
	t.Cleanup(func() { _ = backend.close() })

	// new with no title -> INVALID_PARAMS.
	resp, err := sendQuest(t, tool, map[string]any{"action": "new"})
	// EmbeddedTransport surfaces a ProtocolError as a Go error, not resp.Error.
	if err == nil {
		if resp != nil && resp.Error != nil {
			if resp.Error.Code != "INVALID_PARAMS" {
				t.Fatalf("expected INVALID_PARAMS, got %s", resp.Error.Code)
			}
			return
		}
		t.Fatal("expected an error for missing title")
	}
	var pe *plugin.ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
		t.Fatalf("expected INVALID_PARAMS protocol error, got %v", err)
	}
}
