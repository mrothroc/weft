package pluginproxy

import (
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

func TestRegister_BareToolInitialSameRankDifferentOwnersDropsBoth(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "bare-same-rank-initial-drop"

	alpha := bareDedupTool(name, "alpha-owner", 10, &fakeTransport{})
	beta := bareDedupTool(name, "beta-owner", 10, &fakeTransport{})
	if err := Register(root, []app.ActiveBundleTool{alpha, beta}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if childByName(root, name) != nil {
		t.Fatalf("same-rank different-owner bare tool registered command %q, want dropped", name)
	}
	if got := lookupTool(name); got.Name != "" {
		t.Fatalf("lookupTool(%q) = %+v, want zero value", name, got)
	}
}

func TestRegister_BareToolRefreshSameRankDifferentOwnersClearsStaleRoute(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "bare-same-rank-refresh-drop"

	seedTransport := &fakeTransport{}
	if err := Register(root, []app.ActiveBundleTool{bareDedupTool(name, "seed-owner", 1, seedTransport)}); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if childByName(root, name) == nil {
		t.Fatalf("seed bare tool command %q not registered", name)
	}
	if got := lookupTool(name); got.Transport != seedTransport {
		t.Fatalf("seed lookupTool(%q) transport = %p, want %p", name, got.Transport, seedTransport)
	}

	alpha := bareDedupTool(name, "alpha-owner", 10, &fakeTransport{})
	beta := bareDedupTool(name, "beta-owner", 10, &fakeTransport{})
	if err := Register(root, []app.ActiveBundleTool{alpha, beta}); err != nil {
		t.Fatalf("second Register: %v", err)
	}

	if got := lookupTool(name); got.Name != "" {
		t.Fatalf("lookupTool(%q) after conflict = %+v, want zero value", name, got)
	}
	if childByName(root, name) != nil {
		t.Fatalf("same-rank different-owner refresh conflict left command %q attached, want removed", name)
	}
}

func TestRegister_BareToolInitialThirdSameRankDifferentOwnerDropsAll(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "bare-third-same-rank-different-owner-drop"

	first := bareDedupTool(name, "shared-owner", 10, &fakeTransport{})
	second := bareDedupTool(name, "shared-owner", 10, &fakeTransport{})
	third := bareDedupTool(name, "other-owner", 10, &fakeTransport{})
	if err := Register(root, []app.ActiveBundleTool{first, second, third}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if childByName(root, name) != nil {
		t.Fatalf("third same-rank different-owner bare tool registered command %q, want dropped", name)
	}
	if got := lookupTool(name); got.Name != "" {
		t.Fatalf("lookupTool(%q) = %+v, want zero value", name, got)
	}
}

func TestRegister_BareToolSameRankSameOwnerKeepsWinner(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "bare-same-rank-same-owner-wins"

	winnerTransport := &fakeTransport{}
	loserTransport := &fakeTransport{}
	winner := bareDedupTool(name, "shared-owner", 10, winnerTransport)
	loser := bareDedupTool(name, "shared-owner", 10, loserTransport)
	if err := Register(root, []app.ActiveBundleTool{winner, loser}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if childByName(root, name) == nil {
		t.Fatalf("same-owner bare tool command %q not registered", name)
	}
	got := lookupTool(name)
	if got.Name != name {
		t.Fatalf("lookupTool(%q) returned empty entry: %+v", name, got)
	}
	if got.Transport != winnerTransport {
		t.Fatalf("same-owner same-rank winner transport = %p, want %p", got.Transport, winnerTransport)
	}
	_ = loserTransport
}

func TestRegister_BareToolThreeSameRankSameOwnerKeepsWinner(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "bare-three-same-rank-same-owner-wins"

	winnerTransport := &fakeTransport{}
	secondTransport := &fakeTransport{}
	thirdTransport := &fakeTransport{}
	winner := bareDedupTool(name, "shared-owner-three", 10, winnerTransport)
	second := bareDedupTool(name, "shared-owner-three", 10, secondTransport)
	third := bareDedupTool(name, "shared-owner-three", 10, thirdTransport)
	if err := Register(root, []app.ActiveBundleTool{winner, second, third}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if childByName(root, name) == nil {
		t.Fatalf("three same-owner bare tool command %q not registered", name)
	}
	got := lookupTool(name)
	if got.Name != name {
		t.Fatalf("lookupTool(%q) returned empty entry: %+v", name, got)
	}
	if got.Transport != winnerTransport {
		t.Fatalf("three same-owner same-rank winner transport = %p, want %p", got.Transport, winnerTransport)
	}
	_, _ = secondTransport, thirdTransport
}

func TestRegister_BareToolDifferentRankDifferentOwnerKeepsHigherRank(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "bare-different-rank-high-wins"

	lowTransport := &fakeTransport{}
	highTransport := &fakeTransport{}
	low := bareDedupTool(name, "low-owner", 1, lowTransport)
	high := bareDedupTool(name, "high-owner", 10, highTransport)
	if err := Register(root, []app.ActiveBundleTool{low, high}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if childByName(root, name) == nil {
		t.Fatalf("different-rank bare tool command %q not registered", name)
	}
	got := lookupTool(name)
	if got.OwnerPlugin != "high-owner" {
		t.Fatalf("lookupTool(%q) owner = %q, want high-owner", name, got.OwnerPlugin)
	}
	if got.Transport != highTransport {
		t.Fatalf("different-rank winner transport = %p, want %p", got.Transport, highTransport)
	}
	_ = lowTransport
}

func TestRegister_ActionToolSameRankDifferentOwnersDropsWholeName(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "action-same-rank-different-owner-drop"

	alpha := dedupTool(name, "alpha-action-owner", 10, &fakeTransport{}, actionSchema())
	beta := dedupTool(name, "beta-action-owner", 10, &fakeTransport{}, actionSchema())
	if err := Register(root, []app.ActiveBundleTool{alpha, beta}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if childByName(root, name) != nil {
		t.Fatalf("same-rank different-owner action tool registered command %q, want dropped", name)
	}
	if got := lookupTool(name); got.Name != "" {
		t.Fatalf("lookupTool(%q) = %+v, want zero value", name, got)
	}
	if got := lookupActionTool(name, "status"); got.Name != "" {
		t.Fatalf("lookupActionTool(%q, status) = %+v, want zero value", name, got)
	}
}

func TestRegister_MixedToolSameRankDifferentOwnersDropsWholeName(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "mixed-same-rank-different-owner-drop"

	action := dedupTool(name, "action-owner", 10, &fakeTransport{}, actionSchema())
	bare := bareDedupTool(name, "bare-owner", 10, &fakeTransport{})
	if err := Register(root, []app.ActiveBundleTool{action, bare}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	if childByName(root, name) != nil {
		t.Fatalf("same-rank different-owner mixed tool registered command %q, want dropped", name)
	}
	if got := lookupTool(name); got.Name != "" {
		t.Fatalf("lookupTool(%q) = %+v, want zero value", name, got)
	}
	if got := lookupActionTool(name, "status"); got.Name != "" {
		t.Fatalf("lookupActionTool(%q, status) = %+v, want zero value", name, got)
	}
}

func TestRegister_MixedRefreshBareWinnerRefreshesActionRoute(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "mixed-refresh-bare-winner-action-route"

	phaseOne := []app.ActiveBundleTool{
		dedupTool(name, "acme", 10, nil, bareSchema()),
		dedupTool(name, "acme", 10, nil, actionSchemaWithActions("status")),
	}
	if err := Register(root, phaseOne); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	cmd := childByName(root, name)
	if cmd == nil {
		t.Fatalf("mixed tool command %q not registered", name)
	}
	if childByName(cmd, "status") == nil {
		t.Fatalf("mixed tool command %q missing status action after first Register", name)
	}

	bareLive := &fakeTransport{}
	actionLive := &fakeTransport{}
	phaseTwo := []app.ActiveBundleTool{
		dedupTool(name, "acme", 10, bareLive, bareSchema()),
		dedupTool(name, "acme", 10, actionLive, actionSchemaWithActions("status")),
	}
	if err := Register(root, phaseTwo); err != nil {
		t.Fatalf("second Register: %v", err)
	}

	if got := lookupTool(name); got.Transport != bareLive {
		t.Fatalf("lookupTool(%q) transport = %p, want bare live %p", name, got.Transport, bareLive)
	}
	if got := lookupActionTool(name, "status"); got.Transport != actionLive {
		t.Fatalf("lookupActionTool(%q, status) transport = %p, want action live %p", name, got.Transport, actionLive)
	}
}

func TestRegister_ActionRefreshUpdatesBareNameFallbackRoute(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "action-refresh-updates-bare-fallback"

	if err := Register(root, []app.ActiveBundleTool{
		dedupTool(name, "acme", 10, nil, actionSchemaWithActions("status")),
	}); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	actionLive := &fakeTransport{}
	if err := Register(root, []app.ActiveBundleTool{
		dedupTool(name, "acme", 10, actionLive, actionSchemaWithActions("status")),
	}); err != nil {
		t.Fatalf("second Register: %v", err)
	}

	if got := lookupTool(name); got.Transport != actionLive {
		t.Fatalf("lookupTool(%q) transport = %p, want action live %p", name, got.Transport, actionLive)
	}
}

// TestRegister_HostShimRefreshDoesNotClaimBareName pins the host-shim
// consistency invariant: when the refresh path (existing != nil) re-registers
// an action tool whose command is a pre-existing host shim, it must NOT claim
// the bare-name route in toolByName — the static host parent owns the RunE,
// exactly as the initial-registration path leaves it. Only the merged action
// subcommands refresh. Without the guard the refresh path would populate
// toolByName for a host shim, diverging from the initial path.
func TestRegister_HostShimRefreshDoesNotClaimBareName(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	name := "hostshimproxy"
	shim := &cobra.Command{Use: name, Short: "host shim parent"}
	root.AddCommand(shim)

	tool := func(transport *fakeTransport) app.ActiveBundleTool {
		return dedupTool(name, "weft-local", 10, transport, actionSchemaWithActions("status"))
	}

	// Phase 1: merge action subcommands into the host shim (Transport=nil).
	if err := Register(root, []app.ActiveBundleTool{tool(nil)}); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if childByName(shim, "status") == nil {
		t.Fatalf("status action not merged into host shim after first Register")
	}
	if got := lookupTool(name); got.Name != "" {
		t.Fatalf("host shim claimed bare-name route after first Register: %+v", got)
	}

	// Phase 2: refresh path (registered[name] now holds the shim). The action
	// route must refresh to the live transport, but the bare name must stay
	// unclaimed.
	live := &fakeTransport{}
	if err := Register(root, []app.ActiveBundleTool{tool(live)}); err != nil {
		t.Fatalf("second Register: %v", err)
	}
	if got := lookupActionTool(name, "status"); got.Transport != live {
		t.Fatalf("host shim action transport not refreshed: got %p want %p", got.Transport, live)
	}
	if got := lookupTool(name); got.Name != "" {
		t.Fatalf("host shim claimed bare-name route on refresh: %+v", got)
	}
}

func bareDedupTool(name, owner string, rank int, transport *fakeTransport) app.ActiveBundleTool {
	return dedupTool(name, owner, rank, transport, bareSchema())
}

func dedupTool(name, owner string, rank int, transport *fakeTransport, schema map[string]any) app.ActiveBundleTool {
	return app.ActiveBundleTool{
		Name:        name,
		Description: "Bare dedup test command",
		Schema:      schema,
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: owner,
		SourceRank:  rank,
		Transport:   transport,
	}
}
