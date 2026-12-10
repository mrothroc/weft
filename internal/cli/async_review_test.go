package cli

// Async review + status polling is surfaced on the releases/designs/code review
// tools through the CLI plugin proxy: the weft-local plugin schemas declare an
// `async` boolean on the review action and a status-poll action (code/designs:
// `status`; releases: `review_status`, disambiguated from the release `status`
// attribute) with `session_id` + `cursor`. The proxy builds the cobra
// subcommands and flags from those schemas at startup.
//
// These tests lock in that CLI surface by loading the REAL shipped schemas,
// building the proxy command tree, and asserting the `--async` flag and the
// status subcommand (with `--session-id` + `--cursor`) exist. The plugin-side
// handler behavior (session_id emission + terminal status envelope) is covered
// by plugins/weft-local live handler tests. This replaces the earlier
// asyncReviewNotSupported/reviewStatusRunE stub, which returned a
// "requires cloud mode" navigational error and was never wired into the proxy
// dispatch path.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
)

// reviewToolSurface names a review tool and the action-vocabulary it uses for
// its status poll.
type reviewToolSurface struct {
	tool         string
	statusAction string
}

var reviewToolSurfaces = []reviewToolSurface{
	{tool: "code", statusAction: "status"},
	{tool: "designs", statusAction: "status"},
	{tool: "releases", statusAction: "review_status"},
}

// loadReviewTool builds an ActiveBundleTool from a shipped weft-local schema the
// same way the app boot path does (FlattenPluginSchema + ActionSchemasByName),
// so the proxy sees the exact per-action flag surface production ships.
func loadReviewTool(t *testing.T, tool string) app.ActiveBundleTool {
	t.Helper()
	path := filepath.Join("..", "..", "plugins", "weft-local", "schemas", tool+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read schema %s: %v", path, err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parse schema %s: %v", path, err)
	}
	return app.ActiveBundleTool{
		Name:          tool,
		Description:   tool + " tool",
		Schema:        mcp.FlattenPluginSchema(schema),
		ActionSchemas: mcp.ActionSchemasByName(schema),
		Component:     "tools",
		OwnerPlugin:   "weft-local",
		SourceRank:    1,
	}
}

// registerReviewTool builds the proxy command tree for one review tool on a
// fresh root and returns that root. The registry is reset on cleanup so the
// package-level proxy singleton does not leak state across tests.
func registerReviewTool(t *testing.T, tool string) *cobra.Command {
	t.Helper()
	root := &cobra.Command{Use: "weft"}
	if err := pluginproxy.Register(root, []app.ActiveBundleTool{loadReviewTool(t, tool)}); err != nil {
		t.Fatalf("Register %s: %v", tool, err)
	}
	t.Cleanup(func() { pluginproxy.Reset(root) })
	return root
}

func TestAsyncReview_ReviewSubcommandsExposeAsyncFlag(t *testing.T) {
	for _, s := range reviewToolSurfaces {
		t.Run(s.tool, func(t *testing.T) {
			root := registerReviewTool(t, s.tool)
			parent := childCommandNamed(root, s.tool)
			if parent == nil {
				t.Fatalf("proxy did not build %q parent command", s.tool)
			}
			review := childCommandNamed(parent, "review")
			if review == nil {
				t.Fatalf("%s: proxy did not build the review subcommand", s.tool)
			}
			if review.Flags().Lookup("async") == nil {
				t.Errorf("%s review: missing --async flag", s.tool)
			}
		})
	}
}

func TestReviewStatus_StatusSubcommandsExposeSessionAndCursor(t *testing.T) {
	for _, s := range reviewToolSurfaces {
		t.Run(s.tool, func(t *testing.T) {
			root := registerReviewTool(t, s.tool)
			parent := childCommandNamed(root, s.tool)
			if parent == nil {
				t.Fatalf("proxy did not build %q parent command", s.tool)
			}
			status := childCommandNamed(parent, s.statusAction)
			if status == nil {
				t.Fatalf("%s: proxy did not build the %q status subcommand", s.tool, s.statusAction)
			}
			if status.Flags().Lookup("session-id") == nil {
				t.Errorf("%s %s: missing --session-id flag", s.tool, s.statusAction)
			}
			if status.Flags().Lookup("cursor") == nil {
				t.Errorf("%s %s: missing --cursor flag", s.tool, s.statusAction)
			}
		})
	}
}
