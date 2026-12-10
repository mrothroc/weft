package app

import (
	"context"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// A preferred owner that declares a tool but has no transport is a precedence
// inversion, not a legitimate absence: it cannot serve the tool, so the
// lower-rank provider of the same name must be refused, the operator must be
// told which plugin failed to activate, and the fallback transport must never
// be reached. The failure must come from the declaration alone, without any
// schema read.
func TestInactiveHigherRankOwnerBlocksLowerRankFallback(t *testing.T) {
	preferred := selectionFixture{name: "preferred", source: plugin.SourceProject, owner: true, state: string(plugin.StateFailed), noTransport: true, admission: "read"}
	lower := selectionFixture{name: "lower", source: plugin.SourceBundled, owner: true}
	pm, transports, reads := selectionCharacterizationManager(t, []selectionFixture{preferred, lower})
	logs := installCapturingSlog(t)

	raw, rejections := selectActiveBundleToolsWithRejections(pm)
	if *reads != 0 {
		t.Fatalf("transport-less owner read %d schema files; the declaration must name the failure", *reads)
	}
	if len(rejections) != 1 {
		t.Fatalf("rejections=%+v; want exactly one rejection for the inactive owner", rejections)
	}
	rejection := rejections[0]
	if rejection.Name != "probe" || rejection.PluginName != "preferred" || rejection.PluginPath != "/fixture/preferred" || rejection.SourceRank != 4 || rejection.SchemaPath != "schemas/probe.json" {
		t.Fatalf("rejection provenance lost: %+v", rejection)
	}
	if !strings.Contains(rejection.Reason, "preferred") || !strings.Contains(rejection.Reason, string(plugin.StateFailed)) {
		t.Fatalf("reason must name the inactive plugin and its state: %q", rejection.Reason)
	}

	logs.Reset()
	got := finalizeBundleTools(raw, rejections, nil, nil)
	if len(got) != 1 || got[0].OwnerPlugin != "lower" {
		t.Fatalf("selected=%v; want only the lower-rank fallback %q", got, "lower")
	}
	if got[0].Blocked == nil {
		t.Fatalf("lower-rank fallback was not blocked: %+v", got[0])
	}
	blocked := got[0].Blocked
	if blocked.Tool != "probe" || blocked.RejectedPlugin != "preferred" || blocked.RejectedRank != 4 || blocked.ServingPlugin != "lower" || blocked.ServingRank != 1 {
		t.Fatalf("BlockedTool does not name the inactive owner: %+v", blocked)
	}
	if !strings.Contains(blocked.Reason, "preferred") || !strings.Contains(blocked.Reason, string(plugin.StateFailed)) {
		t.Fatalf("BlockedTool reason must name the inactive plugin and its state: %q", blocked.Reason)
	}
	if logged := logs.String(); strings.Count(logged, "plugin tool precedence inversion:") != 1 || !strings.Contains(logged, `"level":"ERROR"`) {
		t.Fatalf("want exactly one ERROR inversion announcement: %s", logged)
	}

	result, err := buildPluginProxyTools(got)[0].Handle(context.Background(), gomcp.CallToolRequest{})
	if err != nil || !result.IsError {
		t.Fatalf("dispatch result=%+v err=%v; want refusal", result, err)
	}
	if transports["lower"].calls != 0 {
		t.Fatalf("lower-rank fallback transport was called %d times; want 0", transports["lower"].calls)
	}
	if transports["preferred"].calls != 0 {
		t.Fatalf("transport-less owner transport was called %d times; want 0", transports["preferred"].calls)
	}
}

// The positive control for the inversion rule: the same two plugins with the
// preferred owner active. The tool is served by the owner, nothing is blocked,
// and the lower-rank provider's transport is never reached.
func TestActiveHigherRankOwnerServesTool(t *testing.T) {
	preferred := selectionFixture{name: "preferred", source: plugin.SourceProject, owner: true, state: string(plugin.StateActive)}
	lower := selectionFixture{name: "lower", source: plugin.SourceBundled, owner: true}
	pm, transports, reads := selectionCharacterizationManager(t, []selectionFixture{preferred, lower})
	logs := installCapturingSlog(t)

	raw, rejections := selectActiveBundleToolsWithRejections(pm)
	if len(rejections) != 0 {
		t.Fatalf("active owner produced rejections: %+v", rejections)
	}
	got := finalizeBundleTools(raw, rejections, nil, nil)
	if len(got) != 1 || got[0].OwnerPlugin != "preferred" || got[0].Blocked != nil {
		t.Fatalf("selected=%+v; want %q served and unblocked", got, "preferred")
	}
	if logged := logs.String(); strings.Contains(logged, "plugin tool precedence inversion:") {
		t.Fatalf("positive control announced an inversion: %s", logged)
	}

	result, err := buildPluginProxyTools(got)[0].Handle(context.Background(), gomcp.CallToolRequest{})
	if err != nil || result.IsError {
		t.Fatalf("dispatch result=%+v err=%v; want success", result, err)
	}
	if transports["preferred"].calls != 1 || transports["lower"].calls != 0 {
		t.Fatalf("calls preferred=%d lower=%d; want 1/0", transports["preferred"].calls, transports["lower"].calls)
	}
	if text := result.Content[0].(gomcp.TextContent).Text; !strings.Contains(text, "preferred") {
		t.Fatalf("served result did not come from the preferred owner: %s", text)
	}
	if *reads != 0 {
		t.Fatalf("inline-schema control read %d schema files", *reads)
	}
}

// The operator remedy in BlockedTool.Error() depends on why the preferred
// owner was rejected: a transport-less (inactive) owner must be told to fix
// its activation, while a schema/asset rejection keeps the bundle-asset
// remedy. The shared prefix up to the fallback refusal stays identical.
func TestBlockedToolRemedyDependsOnRejectionKind(t *testing.T) {
	blockedText := func(t *testing.T, fixtures []selectionFixture) string {
		t.Helper()
		pm, _, _ := selectionCharacterizationManager(t, fixtures)
		raw, rejections := selectActiveBundleToolsWithRejections(pm)
		got := finalizeBundleTools(raw, rejections, nil, nil)
		if len(got) != 1 || got[0].Blocked == nil {
			t.Fatalf("want one blocked fallback, got %+v", got)
		}
		return got[0].Blocked.Error()
	}

	activation := blockedText(t, []selectionFixture{
		{name: "preferred", source: plugin.SourceProject, owner: true, state: string(plugin.StateFailed), noTransport: true, admission: "read"},
		{name: "lower", source: plugin.SourceBundled, owner: true},
	})
	if !strings.Contains(activation, "activation") || !strings.Contains(activation, "restart") {
		t.Fatalf("no-transport remedy must name activation and restart: %s", activation)
	}
	if strings.Contains(activation, "bundle assets") {
		t.Fatalf("no-transport remedy must not mention bundle assets: %s", activation)
	}
	if !strings.Contains(activation, "refusing fallback to serving plugin") {
		t.Fatalf("shared refusal prefix changed: %s", activation)
	}

	control := blockedText(t, []selectionFixture{
		{name: "preferred", source: plugin.SourceProject, owner: true, admission: "read"},
		{name: "lower", source: plugin.SourceBundled, owner: true},
	})
	if !strings.Contains(control, "Repair the rejected plugin's bundle assets") {
		t.Fatalf("schema remedy must still advise repairing bundle assets: %s", control)
	}
	if strings.Contains(control, "activation") {
		t.Fatalf("schema remedy must not mention activation: %s", control)
	}
}

// The rejection source is owner-scoped: a non-owner with no transport must not
// manufacture a rejection (and must not read a schema) even though it declares
// the same tool.
func TestTransportlessNonOwnerProducesNoRejection(t *testing.T) {
	nonowner := selectionFixture{name: "bystander", source: plugin.SourceProject, noTransport: true, admission: "read"}
	pm, _, reads := selectionCharacterizationManager(t, []selectionFixture{nonowner})

	_, rejections := selectActiveBundleToolsWithRejections(pm)
	if len(rejections) != 0 {
		t.Fatalf("transport-less non-owner produced rejections: %+v", rejections)
	}
	if *reads != 0 {
		t.Fatalf("transport-less non-owner read %d schema files", *reads)
	}
}
