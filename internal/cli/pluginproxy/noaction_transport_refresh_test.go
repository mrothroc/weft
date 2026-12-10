package pluginproxy

import (
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

// TestRegister_NoActionTool_RefreshesTransportOnSecondRegister guards the
// two-phase registration contract for bare (no-action) top-level tools such
// as `weft export` / `weft import`.
//
// The host registers proxy commands twice: once at init() (before any plugin
// transport exists, so Transport is nil) and again from PersistentPreRunE
// once the plugin manager has wired the real transports. Action-bearing tools
// refresh their live transport via mergeActions -> registerActionTool, but a
// bare tool has no action subcommands to re-register. Before the fix the
// second Register left the proxy registry holding the first (nil-transport)
// entry, so the dispatch closure's lookupTool returned a tool with no
// transport and `weft export` failed with PROVIDER_UNAVAILABLE: no transport.
//
// This test asserts the registry entry the dispatch closure reads points at
// the transport supplied on the SECOND Register call.
func TestRegister_NoActionTool_RefreshesTransportOnSecondRegister(t *testing.T) {
	root := &cobra.Command{Use: "weft"}

	bare := func(transport *fakeTransport) app.ActiveBundleTool {
		return app.ActiveBundleTool{
			Name:        "export",
			Description: "Export the active store to a portable interchange file",
			Schema:      bareSchema(),
			Component:   "tools",
			Timeout:     time.Second,
			OwnerPlugin: "weft-local",
			Transport:   transport,
		}
	}

	// Phase 1: init()-time registration with no live transport.
	if err := Register(root, []app.ActiveBundleTool{bare(nil)}); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if childByName(root, "export") == nil {
		t.Fatal("export command not registered after first Register")
	}

	// Phase 2: PersistentPreRunE-time registration with the real transport.
	live := &fakeTransport{}
	if err := Register(root, []app.ActiveBundleTool{bare(live)}); err != nil {
		t.Fatalf("second Register: %v", err)
	}

	// The dispatch closure reads the live tool via lookupTool(toolName).
	got := lookupTool("export")
	if got.Name != "export" {
		t.Fatalf("lookupTool(export) returned empty entry: %+v", got)
	}
	if got.Transport != live {
		t.Fatalf("no-action tool transport not refreshed on second Register: got %p want %p", got.Transport, live)
	}
}

// TestRegister_NoActionTool_RefreshHonorsSourceRank guards that when the
// second Register call carries multiple same-named bare candidates (e.g. a
// project-local plugin and the bundled plugin both advertise `export`), the
// transport refresh registers the HIGHEST-rank candidate, not whichever
// happens to be last in the slice. The group is sorted SourceRank DESC, so
// the winner is group[0]; a naive loop would last-write-wins the lowest rank.
func TestRegister_NoActionTool_RefreshHonorsSourceRank(t *testing.T) {
	root := &cobra.Command{Use: "weft"}

	bare := func(owner string, rank int, transport *fakeTransport) app.ActiveBundleTool {
		return app.ActiveBundleTool{
			Name:        "export",
			Description: "Export the active store to a portable interchange file",
			Schema:      bareSchema(),
			Component:   "tools",
			Timeout:     time.Second,
			OwnerPlugin: owner,
			SourceRank:  rank,
			Transport:   transport,
		}
	}

	// Phase 1: init()-time registration (single candidate, no transport).
	if err := Register(root, []app.ActiveBundleTool{bare("seed", 0, nil)}); err != nil {
		t.Fatalf("first Register: %v", err)
	}

	// Phase 2: two same-named bare candidates with distinct ranks/transports.
	// The high-rank one is intentionally NOT last in the slice so a
	// last-write-wins bug would pick the low-rank loser.
	winnerTransport := &fakeTransport{}
	loserTransport := &fakeTransport{}
	group := []app.ActiveBundleTool{
		bare("high-rank", 10, winnerTransport),
		bare("low-rank", 1, loserTransport),
	}
	if err := Register(root, group); err != nil {
		t.Fatalf("second Register: %v", err)
	}

	got := lookupTool("export")
	if got.OwnerPlugin != "high-rank" {
		t.Fatalf("transport refresh picked owner %q, want high-rank", got.OwnerPlugin)
	}
	if got.Transport != winnerTransport {
		t.Fatalf("transport refresh did not honor SourceRank: got %p want winner %p", got.Transport, winnerTransport)
	}
	_ = loserTransport
}
