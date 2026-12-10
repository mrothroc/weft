package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestToolCatalogWarnsWhenHelpAdvertisesSkippedDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name, source, reason      string
		state                     plugin.PluginState
		preferred, equal, blocked bool
		wantRead                  bool
	}{
		{name: "shadowed nonowner", source: plugin.SourceProject, state: plugin.StateActive, reason: "not_component_owner", wantRead: true},
		{name: "nonowner never booted", source: plugin.SourceProject, state: plugin.StateLoaded, reason: "not_component_owner", wantRead: true},
		{name: "preferred never booted", source: plugin.SourceProject, state: plugin.StateLoaded, preferred: true, reason: "not_booted", wantRead: true},
		{name: "failed nonpreferred", source: plugin.SourceProject, state: plugin.StateFailed, reason: "failed", wantRead: true},
		{name: "identical schemas", source: plugin.SourceProject, state: plugin.StateFailed, equal: true, wantRead: true},
		{name: "no rank inversion", source: plugin.SourceBundled, state: plugin.StateFailed},
		{name: "preferred failure already diagnosed", source: plugin.SourceProject, state: plugin.StateFailed, preferred: true, blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm, _, _ := selectionCharacterizationManager(t, []selectionFixture{
				{name: "survivor", source: plugin.SourceBundled, owner: true},
				{name: "skipped", source: tc.source, kind: "stdio", state: string(tc.state)},
			})
			survivor, _ := pm.GetPlugin("survivor")
			survivor.Discovered.Manifest.Bundle.Tools[0].Schema = divergenceSchema(t, "live_only")
			skipped, _ := pm.GetPlugin("skipped")
			if tc.preferred {
				// Add a preferred declaration without making it a published owner.
				skipped.Discovered.Manifest.Components.Set("extra", &plugin.Component{Enabled: true})
			}
			tool := &skipped.Discovered.Manifest.Bundle.Tools[0]
			tool.Schema = nil
			tool.SchemaPath = "probe.json"
			property := "boot_probe"
			if tc.equal {
				property = "live_only"
			}
			schema, err := json.Marshal(divergenceSchema(t, property))
			if err != nil {
				t.Fatal(err)
			}
			reads := 0
			skipped.Discovered.ReadFile = func(path string) ([]byte, error) {
				if path != tool.SchemaPath {
					t.Errorf("unexpected asset read %q", path)
				}
				reads++
				return schema, nil
			}

			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			a := &App{pluginManager: pm}
			for range 2 {
				selected := a.ActiveBundleTools()
				if len(selected) != 1 || selected[0].OwnerPlugin != "survivor" || (selected[0].Blocked != nil) != tc.blocked {
					t.Fatalf("unexpected live selection: %+v", selected)
				}
			}

			type warning struct {
				Code, Level, Tool, Reason string
				SkippedPlugin             string   `json:"skipped_plugin"`
				SkippedSource             string   `json:"skipped_source"`
				SkippedRank               int      `json:"skipped_rank"`
				ServingPlugin             string   `json:"serving_plugin"`
				ServingRank               int      `json:"serving_rank"`
				MissingFromDispatch       []string `json:"missing_from_dispatch"`
				MissingFromHelp           []string `json:"missing_from_help"`
			}
			var warnings []warning
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				if !strings.Contains(line, "PLUGIN_TOOL_HELP_DISPATCH_DIVERGENCE") {
					continue
				}
				var record warning
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
				warnings = append(warnings, record)
			}
			if tc.reason == "" {
				if len(warnings) != 0 {
					t.Errorf("unexpected divergence WARN: %+v", warnings)
				}
			} else if len(warnings) != 1 {
				t.Errorf("want exactly one PLUGIN_TOOL_HELP_DISPATCH_DIVERGENCE WARN for probe (reason %s, list.boot_probe missing from dispatch), got %d", tc.reason, len(warnings))
			} else if w := warnings[0]; w.Code != "PLUGIN_TOOL_HELP_DISPATCH_DIVERGENCE" || w.Level != "WARN" ||
				w.Tool != "probe" || w.Reason != tc.reason || w.SkippedPlugin != "skipped" || w.SkippedSource != tc.source ||
				w.SkippedRank != plugin.PluginSourceRank(tc.source) || w.ServingPlugin != "survivor" || w.ServingRank != plugin.PluginSourceRank(plugin.SourceBundled) ||
				!slices.Equal(w.MissingFromDispatch, []string{"list.boot_probe"}) || !slices.Equal(w.MissingFromHelp, []string{"list.live_only"}) {
				t.Errorf("incorrect divergence WARN: %+v", w)
			}
			if (reads != 0) != tc.wantRead {
				t.Errorf("skipped schema read %d times, want any read=%v", reads, tc.wantRead)
			}
		})
	}
}

func divergenceSchema(t *testing.T, property string) map[string]any {
	t.Helper()
	var schema map[string]any
	if err := json.Unmarshal([]byte(`{
		"type":"object",
		"properties":{"action":{"type":"string","enum":["list","get"]}},
		"oneOf":[{"properties":{"action":{"const":"list"}}},{"properties":{"action":{"const":"get"},"id":{"type":"string"}}}]
	}`), &schema); err != nil {
		t.Fatal(err)
	}
	branch := schema["oneOf"].([]any)[0].(map[string]any)
	branch["properties"].(map[string]any)[property] = map[string]any{"type": "string"}
	return schema
}
