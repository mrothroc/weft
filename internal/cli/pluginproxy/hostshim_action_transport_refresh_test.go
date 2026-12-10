package pluginproxy

import (
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

// TestRegister_HostShimActionTool_RefreshesTransportOnSecondRegister mirrors
// the nil-transport refresh path for a pre-existing parent:
//
//  1. A host command declares an empty parent at init().
//  2. bootstrapEmbeddedProxyTools merges the tool's action subcommands into
//     that shim from the embedded manifest with Transport=nil (no plugin
//     process exists yet).
//  3. initApp calls Register again with the live selection; the registry
//     entry behind each action subcommand must now carry the wired
//     transport, otherwise dispatch fails PROVIDER_UNAVAILABLE
//     "no transport" even though the plugin advertises the tool.
//
// The cloud-mode quest bug lived one layer up (the app-level selection
// dropped the tool entirely, so step 3 never carried it); this test pins the
// proxy half of the invariant — when the second Register DOES carry the
// tool, every action route reaches the live transport.
func TestRegister_HostShimActionTool_RefreshesTransportOnSecondRegister(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	shim := &cobra.Command{Use: "focusshim", Short: "host shim parent"}
	root.AddCommand(shim)

	schema := map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action":     map[string]any{"type": "string", "enum": []any{"status", "lobby"}},
			"workstream": map[string]any{"type": "string", "description": "workstream"},
		},
	}
	tool := func(transport *fakeTransport) app.ActiveBundleTool {
		return app.ActiveBundleTool{
			Name:        "focusshim",
			Description: "cognitive focus tracking",
			Schema:      schema,
			Component:   "tools",
			Timeout:     time.Second,
			OwnerPlugin: "weft-local",
			Transport:   transport,
		}
	}

	// Phase 1: bootstrap-time registration, no live transport.
	if err := Register(root, []app.ActiveBundleTool{tool(nil)}); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	for _, action := range []string{"status", "lobby"} {
		if childByName(shim, action) == nil {
			t.Fatalf("action %q not merged into host shim after bootstrap Register", action)
		}
	}

	// Phase 2: live registration with the wired transport.
	live := &fakeTransport{}
	if err := Register(root, []app.ActiveBundleTool{tool(live)}); err != nil {
		t.Fatalf("second Register: %v", err)
	}

	for _, action := range []string{"status", "lobby"} {
		got := lookupActionTool("focusshim", action)
		if got.Name != "focusshim" {
			t.Fatalf("lookupActionTool(focusshim, %s) returned empty entry", action)
		}
		if got.Transport != live {
			t.Fatalf("action %q transport not refreshed on second Register: got %v want %p", action, got.Transport, live)
		}
	}

	// And the dispatch closure actually reaches the live transport.
	stdout, stderr, err := executeCommand(t, root, "focusshim", "lobby")
	if err != nil {
		t.Fatalf("dispatch failed: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	if live.lastReq == nil {
		t.Fatal("dispatch did not reach the live transport")
	}
	if live.lastReq.Component != "tools" {
		t.Fatalf("dispatch component = %q, want tools", live.lastReq.Component)
	}
}
