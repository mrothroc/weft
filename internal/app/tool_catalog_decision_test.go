package app

import (
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func catalogFixture(name string, key, rank int, owner bool) pluginToolCatalogInput {
	return pluginToolCatalogInput{
		Name: name, Path: "/fixture/" + name, State: string(plugin.StateActive), TransportKind: "stdio",
		SourceRank: rank, OwnsComponent: owner, TransportPresent: true,
		Declarations: []catalogDeclaration{{Name: "probe", SchemaPath: "probe.json"}},
		Admitted:     []catalogTool{{Key: key, Name: "probe", OwnerPlugin: name, SourceRank: rank}},
	}
}

func catalogRejectedFixture() pluginToolCatalogInput {
	p := catalogFixture("preferred", 0, 4, true)
	p.Admitted = nil
	p.Rejections = []bundleToolRejection{{Name: "probe", PluginName: p.Name, PluginPath: p.Path, SourceRank: p.SourceRank, SchemaPath: "probe.json", Reason: "schema unavailable"}}
	return p
}

// The decision layer already refuses a lower-rank winner when an owner that
// owns the component carries a rejection without a transport: the rejection is
// appended before the TransportPresent short-circuit and the winner is blocked
// with a catalogInversion announcement. Admission is what synthesizes that
// rejection for a transport-less owner (see unavailableOwnerRejections);
// this pins the pure decision contract on its own values.
func TestToolCatalogDecisionTransportlessOwnerRejectionBlocksLowerWinner(t *testing.T) {
	inactive := catalogFixture("inactive-owner", 0, 4, true)
	inactive.TransportPresent = false
	inactive.Admitted = nil
	inactive.Rejections = []bundleToolRejection{{
		Name: "probe", PluginName: inactive.Name, PluginPath: inactive.Path,
		SourceRank: inactive.SourceRank, SchemaPath: "probe.json",
		Reason: "plugin inactive-owner has no tool transport (state failed)",
	}}
	winner := catalogFixture("lower-owner", 1, 1, true)

	got := ToolCatalogDecision(toolCatalogInput{Plugins: []pluginToolCatalogInput{inactive, winner}})
	if len(got.Selected) != 1 || got.Selected[0].Tool.OwnerPlugin != "lower-owner" {
		t.Fatalf("selected=%+v; want the lower-rank owner %q", got.Selected, "lower-owner")
	}
	record := got.Selected[0].Blocked
	if record == nil || record.RejectedPlugin != "inactive-owner" || record.RejectedRank != 4 || record.ServingPlugin != "lower-owner" || record.ServingRank != 1 {
		t.Fatalf("BlockedTool must name the transport-less owner: %+v", record)
	}
	var inversions []catalogDiagnostic
	for _, diagnostic := range got.Diagnostics {
		if diagnostic.Kind == catalogInversion {
			inversions = append(inversions, diagnostic)
		}
	}
	if len(inversions) != 1 || inversions[0].Tool != "probe" || inversions[0].Rejection.PluginName != "inactive-owner" || !inversions[0].Winner.Blocked {
		t.Fatalf("want exactly one inversion diagnostic naming the transport-less owner: %+v", got.Diagnostics)
	}
}

func TestToolCatalogDecision(t *testing.T) {
	owner, fallback := catalogFixture("owner", 0, 1, true), catalogFixture("fallback", 1, 4, false)
	rejected := catalogRejectedFixture()
	nilOwner := catalogFixture("preferred", 2, 4, true)
	nilOwner.TransportPresent, nilOwner.Admitted = false, nil
	futureRejection := rejected
	futureRejection.TransportPresent = false
	failed, loaded, nonstdio := fallback, fallback, fallback
	failed.State, loaded.State = string(plugin.StateFailed), string(plugin.StateLoaded)
	nonstdio.State, nonstdio.TransportKind = string(plugin.StateLoaded), "http"
	nilNonowner := fallback
	nilNonowner.TransportPresent = false
	failedOwner := owner
	failedOwner.State = string(plugin.StateFailed)
	for _, tc := range []struct {
		name            string
		input           toolCatalogInput
		wantOwner       string
		blocked         bool
		wantDiagnostics []catalogDiagnosticKind
	}{
		{"empty", toolCatalogInput{}, "", false, nil},
		{"owner beats higher nonowner", toolCatalogInput{Plugins: []pluginToolCatalogInput{fallback, owner}}, "owner", false, []catalogDiagnosticKind{catalogShadowed}},
		{"last resort", toolCatalogInput{Plugins: []pluginToolCatalogInput{fallback}}, "fallback", false, []catalogDiagnosticKind{catalogLastResort}},
		{"failed nonowner", toolCatalogInput{Plugins: []pluginToolCatalogInput{failed}}, "", false, []catalogDiagnosticKind{catalogFailed}},
		{"unbooted stdio", toolCatalogInput{Plugins: []pluginToolCatalogInput{loaded}}, "", false, []catalogDiagnosticKind{catalogNotBooted}},
		{"nonstdio loaded", toolCatalogInput{Plugins: []pluginToolCatalogInput{nonstdio}}, "fallback", false, []catalogDiagnosticKind{catalogLastResort}},
		{"owner state is not last resort predicate", toolCatalogInput{Plugins: []pluginToolCatalogInput{failedOwner}}, "owner", false, nil},
		{"nil nonowner", toolCatalogInput{Plugins: []pluginToolCatalogInput{nilNonowner}}, "", false, nil},
		{"nil owner preserves current fallback", toolCatalogInput{Plugins: []pluginToolCatalogInput{nilOwner, owner}}, "owner", false, nil},
		{"rejected owner blocks", toolCatalogInput{Plugins: []pluginToolCatalogInput{rejected, owner}}, "owner", true, []catalogDiagnosticKind{catalogInversion}},
		{"explicit rejection without transport seam", toolCatalogInput{Plugins: []pluginToolCatalogInput{futureRejection, owner}}, "owner", true, []catalogDiagnosticKind{catalogInversion}},
		{"disabled rejection", toolCatalogInput{Plugins: []pluginToolCatalogInput{rejected, owner}, Disabled: map[string]bool{"preferred": true}}, "owner", false, nil},
		{"disabled winner", toolCatalogInput{Plugins: []pluginToolCatalogInput{owner}, Disabled: map[string]bool{"owner": true}}, "", false, nil},
		{"disabled admitted owner suppresses fallback", toolCatalogInput{Plugins: []pluginToolCatalogInput{fallback, owner}, Disabled: map[string]bool{"owner": true}}, "", false, []catalogDiagnosticKind{catalogShadowed}},
		{"unique highest rank", toolCatalogInput{Plugins: []pluginToolCatalogInput{owner, catalogFixture("higher", 2, 3, true)}}, "higher", false, nil},
		{"highest tie drops name", toolCatalogInput{Plugins: []pluginToolCatalogInput{owner, catalogFixture("same", 2, 1, true)}}, "", false, []catalogDiagnosticKind{catalogCollision}},
		{"lower tie cannot defeat highest", toolCatalogInput{Plugins: []pluginToolCatalogInput{owner, catalogFixture("same", 2, 1, true), catalogFixture("highest", 3, 4, true)}}, "highest", false, nil},
		{"core before dedup", toolCatalogInput{Plugins: []pluginToolCatalogInput{owner, rejected}, Core: []catalogTool{{Key: 3, Name: "probe", OwnerPlugin: "core", SourceRank: CoreSourceRank}}}, "core", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := json.Marshal(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			got := ToolCatalogDecision(tc.input)
			again := ToolCatalogDecision(tc.input)
			if !reflect.DeepEqual(got, again) {
				t.Fatalf("nondeterministic: %+v / %+v", got, again)
			}
			var kinds []catalogDiagnosticKind
			for _, d := range got.Diagnostics {
				kinds = append(kinds, d.Kind)
			}
			if !reflect.DeepEqual(kinds, tc.wantDiagnostics) {
				t.Fatalf("diagnostics=%v want %v", kinds, tc.wantDiagnostics)
			}
			if tc.wantOwner == "" {
				if len(got.Selected) != 0 {
					t.Fatalf("unexpected selection: %+v", got.Selected)
				}
			} else {
				if len(got.Selected) != 1 || got.Selected[0].Tool.OwnerPlugin != tc.wantOwner || (got.Selected[0].Blocked != nil) != tc.blocked {
					t.Fatalf("selected=%+v want owner=%s blocked=%v", got.Selected, tc.wantOwner, tc.blocked)
				}
				if tc.blocked {
					want := &BlockedTool{Tool: "probe", RejectedPlugin: "preferred", RejectedPluginPath: "/fixture/preferred", ServingPlugin: "owner", SchemaPath: "probe.json", Reason: "schema unavailable", RejectedRank: 4, ServingRank: 1}
					if !reflect.DeepEqual(got.Selected[0].Blocked, want) || !got.Diagnostics[len(got.Diagnostics)-1].Winner.Blocked {
						t.Fatalf("refusal=%+v diagnostics=%+v", got.Selected[0].Blocked, got.Diagnostics)
					}
					got.Selected[0].Blocked.Reason = "changed output"
				}
				got.Selected[0].Tool.Name = "changed output"
			}
			if len(got.Candidates) > 0 {
				got.Candidates[0].Name = "changed output"
			}
			if len(got.Rejections) > 0 {
				got.Rejections[0].Reason = "changed output"
			}
			after, err := json.Marshal(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) || !reflect.DeepEqual(again, ToolCatalogDecision(tc.input)) {
				t.Fatal("decision aliases or mutates input")
			}
		})
	}
}

func TestToolCatalogDecisionDiagnosticProvenance(t *testing.T) {
	owner := catalogFixture("owner", 0, 1, true)
	owner.Admitted = append(owner.Admitted, catalogTool{Key: 1, Name: "alpha", OwnerPlugin: "owner", SourceRank: 1})
	rejected := catalogRejectedFixture()
	rejected.Rejections = []bundleToolRejection{
		{Name: "probe", PluginName: "zeta", SourceRank: 4, Reason: "zeta"},
		{Name: "probe", PluginName: "alpha", SourceRank: 4, Reason: "first"},
		{Name: "probe", PluginName: "alpha", SourceRank: 4, Reason: "exact tie"},
		{Name: "probe", PluginName: "lower", SourceRank: 3},
		{Name: "alpha", PluginName: "higher", SourceRank: 4, PluginPath: "/higher", SchemaPath: "schema.json", Reason: "missing"},
		{Name: "absent", PluginName: "higher", SourceRank: 4},
	}
	got := ToolCatalogDecision(toolCatalogInput{Plugins: []pluginToolCatalogInput{owner, rejected}})
	if len(got.Diagnostics) != 2 || got.Diagnostics[0].Tool != "alpha" || got.Diagnostics[1].Tool != "probe" {
		t.Fatalf("announcements=%+v", got.Diagnostics)
	}
	if r := got.Diagnostics[1].Rejection; r.PluginName != "alpha" || r.SourceRank != 4 || r.Reason != "first" {
		t.Fatalf("tie-break=%+v", r)
	}
	if r := got.Diagnostics[0].Rejection; r.PluginPath != "/higher" || r.SchemaPath != "schema.json" || r.Reason != "missing" {
		t.Fatalf("provenance=%+v", r)
	}
	if len(got.Selected) != 2 || got.Selected[0].Tool.Key != 0 || got.Selected[1].Tool.Key != 1 {
		t.Fatalf("input order lost: %+v", got.Selected)
	}
}

func TestCatalogAttachmentPreservesRoute(t *testing.T) {
	transport := &countedBundleTransport{}
	route := ActiveBundleTool{Name: "probe", Description: "retained", OwnerPlugin: "owner", SourceRank: 1, Transport: transport, Schema: inlineSchema(), ActionSchemas: map[string]map[string]any{"inspect": inlineSchema()}, Component: "custom", Timeout: 7, PositionalID: "key", ServingIdentity: plugin.ServingPluginIdentity{ID: "owner", Origin: plugin.SourceBundled, Version: "1.2.3"}}
	got := finalizeBundleTools([]ActiveBundleTool{route}, catalogRejectedFixture().Rejections, nil, nil)
	if len(got) != 1 || got[0].Blocked == nil {
		t.Fatal(got)
	}
	got[0].Blocked = nil
	if !reflect.DeepEqual(got[0], route) || route.Blocked != nil {
		t.Fatalf("attachment changed route: %+v", got[0])
	}
	if got := DedupeActiveBundleToolsByOwnerRank([]ActiveBundleTool{route, route}); got == nil || len(got) != 0 {
		t.Fatalf("collision must preserve empty non-nil result: %+v", got)
	}
}
