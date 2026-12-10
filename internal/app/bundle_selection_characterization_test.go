package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type selectionFixture struct {
	name, source, state, kind, admission  string
	owner, disabledComponent, noTransport bool
}

func selectionCharacterizationManager(t *testing.T, fixtures []selectionFixture) (*plugin.PluginManager, map[string]*countedBundleTransport, *int) {
	t.Helper()
	pm := plugin.NewPluginManager()
	transports := map[string]*countedBundleTransport{}
	reads := new(int)
	for _, f := range fixtures {
		manifest := &plugin.Manifest{Name: f.name, Transport: f.kind, Bundle: toolBundle("probe")}
		if f.owner || f.disabledComponent {
			manifest.Components.Set(f.name, &plugin.Component{Enabled: !f.disabledComponent})
		}
		var reader func(string) ([]byte, error)
		if f.admission != "" {
			manifest.Bundle.Tools[0].Schema = nil
			manifest.Bundle.Tools[0].SchemaPath = "schemas/probe.json"
			reader = func(string) ([]byte, error) {
				*reads++
				switch f.admission {
				case "read":
					return nil, errors.New("schema unavailable")
				case "parse":
					return []byte("[broken"), nil
				default:
					return []byte(`{"type":"object"}`), nil
				}
			}
			if f.admission == "no reader" {
				reader = nil
			}
			if f.admission == "no schema" {
				manifest.Bundle.Tools[0].SchemaPath = ""
			}
		}
		transport := &countedBundleTransport{providerShapeTransport: providerShapeTransport{result: json.RawMessage(`{"provider":"` + f.name + `"}`)}}
		transports[f.name] = transport
		var route plugin.Transport = transport
		if f.noTransport {
			route = nil
		}
		pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: manifest, Dir: "/fixture/" + f.name, Source: f.source, ReadFile: reader}, route)
	}
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	for _, f := range fixtures {
		if f.state != "" {
			mp, _ := pm.GetPlugin(f.name)
			mp.State = plugin.PluginState(f.state)
		}
	}
	return pm, transports, reads
}

func TestBundleToolSelectionCharacterization(t *testing.T) {
	owner := selectionFixture{name: "preferred", source: plugin.SourceProject, owner: true}
	lower := selectionFixture{name: "lower", source: plugin.SourceBundled, owner: true}
	bystander := selectionFixture{name: "bystander", source: plugin.SourceProject}
	rejected := owner
	rejected.admission = "read"
	nilOwner := owner
	nilOwner.noTransport, nilOwner.admission = true, "read"
	failed, loaded, active := bystander, bystander, bystander
	failed.state, loaded.state, active.state = string(plugin.StateFailed), string(plugin.StateLoaded), string(plugin.StateActive)
	loaded.kind, active.kind = "stdio", "stdio"
	disabledComponent := loaded
	disabledComponent.disabledComponent = true
	nilFallback := bystander
	nilFallback.noTransport, nilFallback.admission = true, "read"
	tests := []struct {
		name                   string
		plugins                []selectionFixture
		disabled               map[string]bool
		core                   bool
		want                   string
		blocked                bool
		blockedWant            *BlockedTool
		raw, rejections, reads int
	}{
		{name: "owner before higher rank nonowner", plugins: []selectionFixture{lower, bystander}, want: "lower", raw: 1},
		{name: "unique nonowner", plugins: []selectionFixture{bystander}, want: "bystander", raw: 1},
		{name: "failed nonowner", plugins: []selectionFixture{failed}},
		{name: "loaded stdio nonowner", plugins: []selectionFixture{loaded}},
		{name: "active stdio nonowner", plugins: []selectionFixture{active}, want: "bystander", raw: 1},
		{name: "nonstdio loaded nonowner", plugins: []selectionFixture{{name: "remote", state: string(plugin.StateLoaded)}}, want: "remote", raw: 1},
		{name: "disabled component leaves nonbooted nonowner", plugins: []selectionFixture{disabledComponent}},
		{name: "rejected higher rank owner", plugins: []selectionFixture{rejected, lower}, want: "lower", blocked: true, raw: 1, rejections: 1, reads: 1},
		{name: "rejected owner does not suppress last resort", plugins: []selectionFixture{rejected, {name: "lower", source: plugin.SourceBundled}}, want: "lower", blocked: true, raw: 1, rejections: 1, reads: 1},
		{name: "rejected nonowner does not block", plugins: []selectionFixture{{name: "bystander", source: plugin.SourceProject, admission: "read"}, lower}, want: "lower", raw: 1, reads: 1},
		{name: "nil transport owner blocks lower fallback", plugins: []selectionFixture{nilOwner, lower}, want: "lower", blocked: true, raw: 1, rejections: 1, blockedWant: &BlockedTool{Tool: "probe", RejectedPlugin: "preferred", RejectedPluginPath: "/fixture/preferred", RejectedRank: 4, ServingPlugin: "lower", ServingRank: 1, SchemaPath: "schemas/probe.json", Reason: "plugin preferred has no tool transport (state active)", Kind: BlockedByInactivePlugin}},
		{name: "nil transport nonowner absent", plugins: []selectionFixture{nilFallback}},
		{name: "disabled selected tool", plugins: []selectionFixture{lower}, disabled: map[string]bool{"lower": true}, raw: 1},
		{name: "disabled rejection", plugins: []selectionFixture{rejected, lower}, disabled: map[string]bool{"preferred": true}, want: "lower", raw: 1, rejections: 1, reads: 1},
		{name: "disabled owner still suppresses nonowner", plugins: []selectionFixture{lower, bystander}, disabled: map[string]bool{"lower": true}, raw: 1},
		{name: "core merged before dedup", plugins: []selectionFixture{rejected, lower}, core: true, want: "core", raw: 1, rejections: 1, reads: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pm, transports, reads := selectionCharacterizationManager(t, tc.plugins)
			logs := installCapturingSlog(t)
			raw, rejections := selectActiveBundleToolsWithRejections(pm)
			if len(raw) != tc.raw || len(rejections) != tc.rejections || *reads != tc.reads {
				t.Fatalf("raw=%d rejections=%d reads=%d; want %d/%d/%d", len(raw), len(rejections), *reads, tc.raw, tc.rejections, tc.reads)
			}
			var core []ActiveBundleTool
			if tc.core {
				core = []ActiveBundleTool{{Name: "probe", OwnerPlugin: "core", SourceRank: CoreSourceRank, Schema: inlineSchema(), Transport: stubTransport{}}}
			}
			logs.Reset()
			got := finalizeBundleTools(raw, rejections, tc.disabled, core)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected tools: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].OwnerPlugin != tc.want || (got[0].Blocked != nil) != tc.blocked {
				t.Fatalf("owner=%s blocked=%v: got %+v", tc.want, tc.blocked, got)
			}
			if tc.blocked {
				want := tc.blockedWant
				if want == nil {
					want = &BlockedTool{Tool: "probe", RejectedPlugin: "preferred", RejectedPluginPath: "/fixture/preferred", RejectedRank: 4, ServingPlugin: "lower", ServingRank: 1, SchemaPath: "schemas/probe.json", Reason: "schema unavailable"}
				}
				if !reflect.DeepEqual(got[0].Blocked, want) {
					t.Fatalf("blocked=%+v want %+v", got[0].Blocked, want)
				}
				remedy := "Repair the rejected plugin's bundle assets, then retry the CLI command or reload the plugin/restart the MCP session."
				if want.Kind == BlockedByInactivePlugin {
					remedy = "Fix the rejected plugin's activation (check its state and logs), then reload the plugin or restart the MCP session and retry."
				}
				wantText := fmt.Sprintf(`PLUGIN_TOOL_PRECEDENCE_INVERSION: tool %q unavailable: rejected plugin %q (rank %d, path %q), schema %q: %s; refusing fallback to serving plugin %q (rank %d). %s`, want.Tool, want.RejectedPlugin, want.RejectedRank, want.RejectedPluginPath, want.SchemaPath, want.Reason, want.ServingPlugin, want.ServingRank, remedy)
				if got[0].Blocked.Error() != wantText {
					t.Fatal(got[0].Blocked.Error())
				}
			}
			if count := strings.Count(logs.String(), "plugin tool precedence inversion:"); count != map[bool]int{false: 0, true: 1}[tc.blocked] {
				t.Fatalf("inversion count=%d: %s", count, logs.String())
			}
			if tc.want == "core" {
				return
			}
			result, err := buildPluginProxyTools(got)[0].Handle(context.Background(), gomcp.CallToolRequest{})
			calls := transports[tc.want].calls
			if err != nil || result.IsError != tc.blocked || calls != map[bool]int{true: 0, false: 1}[tc.blocked] {
				t.Fatalf("dispatch: result=%+v err=%v calls=%d", result, err, calls)
			}
			if !tc.blocked && !strings.Contains(result.Content[0].(gomcp.TextContent).Text, tc.want) {
				t.Fatal(result)
			}
		})
	}
	t.Run("nil manager", func(t *testing.T) {
		if got := SelectActiveBundleTools(nil); got != nil {
			t.Fatal(got)
		}
	})
	t.Run("ranks and collisions", characterizeBundleRanks)
	t.Run("admission", characterizeBundleAdmission)
	t.Run("inversion tie break", characterizeBundleInversions)
}

func characterizeBundleRanks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sources  []string
		winner   string
		conflict bool
	}{
		{"project", []string{plugin.SourceBundled, plugin.SourceEmbedded, plugin.SourceUser, plugin.SourceProject}, "provider-3", false},
		{"reverse", []string{plugin.SourceProject, plugin.SourceUser, plugin.SourceEmbedded, plugin.SourceBundled}, "provider-0", false},
		{"installed", []string{plugin.SourceEmbedded, plugin.SourceInstalled}, "provider-1", false},
		{"unknown", []string{"unknown"}, "provider-0", false},
		{"same rank drops lower too", []string{plugin.SourceUser, plugin.SourceInstalled, plugin.SourceBundled}, "", true},
		{"lower tie with higher winner", []string{plugin.SourceUser, plugin.SourceInstalled, plugin.SourceProject}, "provider-2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fixtures []selectionFixture
			for i, source := range tc.sources {
				fixtures = append(fixtures, selectionFixture{name: fmt.Sprintf("provider-%d", i), source: source, owner: true})
			}
			pm, _, _ := selectionCharacterizationManager(t, fixtures)
			logs := installCapturingSlog(t)
			got := selectFinalBundleTools(pm, nil, nil)
			if tc.conflict {
				if len(got) != 0 || strings.Count(logs.String(), "MCP catalog dedup: same-rank tool-name conflict; both entries dropped") != 1 || !strings.Contains(logs.String(), `"level":"ERROR"`) || !strings.Contains(logs.String(), `"plugins":["provider-0","provider-1","provider-2"]`) {
					t.Fatalf("got=%+v logs=%s", got, logs)
				}
			} else if len(got) != 1 || got[0].OwnerPlugin != tc.winner || got[0].SourceRank != plugin.PluginSourceRank(tc.sources[len(tc.sources)-1]) && tc.name != "reverse" {
				t.Fatalf("got=%+v", got)
			}
		})
	}
	input := []ActiveBundleTool{makeActiveTool("second", "a", 1), makeActiveTool("first", "b", 1)}
	if got := DedupeActiveBundleToolsByOwnerRank(input); !reflect.DeepEqual(input, got) {
		t.Fatal(got)
	}
}

func characterizeBundleAdmission(t *testing.T) {
	for _, admission := range []string{"read", "parse", "no schema", "no reader", "valid path"} {
		t.Run(admission, func(t *testing.T) {
			pm, _, _ := selectionCharacterizationManager(t, []selectionFixture{{name: "owner", source: plugin.SourceProject, owner: true, admission: admission}})
			selected, rejected := selectActiveBundleToolsWithRejections(pm)
			if admission == "valid path" {
				if len(selected) != 1 || len(rejected) != 0 || selected[0].Component != "tools" || selected[0].Timeout != mcp.DefaultToolTimeout || selected[0].ServingIdentity.ID != "owner" {
					t.Fatalf("selected=%+v rejected=%v", selected, rejected)
				}
			} else if len(selected) != 0 || len(rejected) != 1 || rejected[0].PluginName != "owner" || rejected[0].Reason == "" {
				t.Fatalf("selected=%+v rejected=%v", selected, rejected)
			}
		})
	}
	bundle := toolBundle("configured")
	bundle.Tools[0].Timeout, bundle.Tools[0].Component, bundle.Tools[0].PositionalID = "2s", "custom", "key"
	got := selectBundleTools(bundle, "owner", 3, nil, stubTransport{})
	if len(got) != 1 || got[0].Timeout != 2*time.Second || got[0].Component != "custom" || got[0].PositionalID != "key" {
		t.Fatal(got)
	}
}

func characterizeBundleInversions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rank   int
		absent bool
		want   string
	}{
		{"higher", 4, false, "alpha"}, {"equal", 1, false, ""}, {"lower", 0, false, ""}, {"absent survivor", 4, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "probe"
			if tc.absent {
				name = "absent"
			}
			rejections := []bundleToolRejection{{Name: name, PluginName: "zeta", SourceRank: tc.rank}, {Name: name, PluginName: "alpha", SourceRank: tc.rank}, {Name: name, PluginName: "lower", SourceRank: tc.rank - 1}}
			logs := installCapturingSlog(t)
			got := finalizeBundleTools([]ActiveBundleTool{makeActiveTool("probe", "provider", 1)}, rejections, nil, nil)
			if tc.want == "" {
				if got[0].Blocked != nil || strings.Contains(logs.String(), "precedence inversion") {
					t.Fatal(got, logs)
				}
			} else if got[0].Blocked == nil || got[0].Blocked.RejectedPlugin != tc.want || strings.Count(logs.String(), "precedence inversion:") != 1 {
				t.Fatal(got, logs)
			}
		})
	}
}
