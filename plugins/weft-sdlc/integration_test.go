package weftsdlc_test

import (
	"sort"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/assets"
)

// TestIntegration_WeftSDLCDiscoversViaEmbeddedLoader closes the loop
// between plugins/weft-sdlc and the aggregation pipeline.
//
// It is a black-box test: it goes through plugin.DiscoverEmbedded()
// (the same call site internal/cli uses) rather than touching this
// package's internal vars. That way a regression — manifest pulled
// out of the embed list, embed.go misconfigured, plugin.yaml missing
// a skill, plugin.yaml's slash_commands disagreeing with commands/ —
// fails this test loudly.
func TestIntegration_WeftSDLCDiscoversViaEmbeddedLoader(t *testing.T) {
	discovered, err := plugin.DiscoverEmbedded()
	if err != nil {
		t.Fatalf("DiscoverEmbedded: %v", err)
	}

	var sdlc *plugin.DiscoveredPlugin
	for i := range discovered {
		if discovered[i].Manifest != nil && discovered[i].Manifest.Name == "weft-sdlc" {
			sdlc = &discovered[i]
			break
		}
	}
	if sdlc == nil {
		names := make([]string, 0, len(discovered))
		for _, dp := range discovered {
			if dp.Manifest != nil {
				names = append(names, dp.Manifest.Name)
			}
		}
		t.Fatalf("weft-sdlc not in embedded plugin set (got %v)", names)
	}
	if sdlc.Source != plugin.SourceEmbedded {
		t.Errorf("weft-sdlc.Source = %q, want %q", sdlc.Source, plugin.SourceEmbedded)
	}
	if sdlc.Manifest.Bundle == nil {
		t.Fatal("weft-sdlc manifest has no bundle; aggregation will skip it silently")
	}

	wantSkillIDs := []string{
		"agent-dispatch-burndown",
		"anti-patterns",
		"brainstorming",
		"code-review-burndown",
		"coordinator-task-discipline",
		"deploy-ceremony",
		"deploy-verification",
		"first-use",
		"objective-verification",
		"plan-breakdown",
		"plan-review-burndown",
		"plan-structure",
		"systematic-debugging",
		"tdd-cycle",
		"test-verification-burndown",
		"walking-skeleton-vs-spike",
	}
	gotSkillIDs := make([]string, 0, len(sdlc.Manifest.Bundle.Skills))
	for _, s := range sdlc.Manifest.Bundle.Skills {
		gotSkillIDs = append(gotSkillIDs, s.ID)
	}
	sort.Strings(gotSkillIDs)
	if !equalStrSlice(gotSkillIDs, wantSkillIDs) {
		t.Errorf("weft-sdlc skills = %v, want %v", gotSkillIDs, wantSkillIDs)
	}

	wantCommandIDs := []string{"plan", "skeleton", "spike"}
	gotCommandIDs := make([]string, 0, len(sdlc.Manifest.Bundle.SlashCommands))
	for _, c := range sdlc.Manifest.Bundle.SlashCommands {
		gotCommandIDs = append(gotCommandIDs, c.ID)
	}
	sort.Strings(gotCommandIDs)
	if !equalStrSlice(gotCommandIDs, wantCommandIDs) {
		t.Errorf("weft-sdlc slash commands = %v, want %v", gotCommandIDs, wantCommandIDs)
	}

	// Every declared skill / command path must be readable through the
	// DiscoveredPlugin.ReadFile callback (the install pipeline's only
	// surface into the plugin filesystem).
	for _, s := range sdlc.Manifest.Bundle.Skills {
		body, err := sdlc.ReadFile(s.Path)
		if err != nil {
			t.Errorf("ReadFile(%q): %v", s.Path, err)
			continue
		}
		if len(body) == 0 {
			t.Errorf("skill %q body is empty", s.ID)
		}
	}
	for _, c := range sdlc.Manifest.Bundle.SlashCommands {
		body, err := sdlc.ReadFile(c.Path)
		if err != nil {
			t.Errorf("ReadFile(%q): %v", c.Path, err)
			continue
		}
		if len(body) == 0 {
			t.Errorf("slash command %q body is empty", c.ID)
		}
	}
}

// TestIntegration_WeftSDLCAggregates verifies the aggregator accepts
// the weft-sdlc bundle without conflict — the
// realistic call site is internal/cli which feeds embedded + disk
// plugins through Aggregate. We synthesize the input from
// DiscoverEmbedded so a future change to the embed wiring also fails
// here.
func TestIntegration_WeftSDLCAggregates(t *testing.T) {
	discovered, err := plugin.DiscoverEmbedded()
	if err != nil {
		t.Fatalf("DiscoverEmbedded: %v", err)
	}

	var bundles []assets.PluginBundle
	for _, dp := range discovered {
		if dp.Manifest == nil || dp.Manifest.Bundle == nil {
			continue
		}
		bundles = append(bundles, assets.PluginBundle{
			PluginName: dp.Manifest.Name,
			Bundle:     dp.Manifest.Bundle,
		})
	}
	merged, err := assets.Aggregate(bundles)
	if err != nil {
		t.Fatalf("Aggregate(embedded): %v", err)
	}

	// 15 weft-sdlc skills must appear in MergedAssets. weft-platform
	// contributes additional platform-authoring skills. Don't lock
	// the exact total — that would couple this test to weft-local /
	// weft-platform. Just assert the SDLC skills are present.
	wantSDLCSkills := map[string]bool{
		"plan-structure":              true,
		"walking-skeleton-vs-spike":   true,
		"tdd-cycle":                   true,
		"brainstorming":               true,
		"objective-verification":      true,
		"anti-patterns":               true,
		"systematic-debugging":        true,
		"coordinator-task-discipline": true,
		"plan-breakdown":              true,
		"plan-review-burndown":        true,
		"agent-dispatch-burndown":     true,
		"code-review-burndown":        true,
		"test-verification-burndown":  true,
		"deploy-ceremony":             true,
		"deploy-verification":         true,
	}
	for _, s := range merged.Skills {
		if s.SourcePlugin == "weft-sdlc" {
			delete(wantSDLCSkills, s.SourceID)
		}
	}
	if len(wantSDLCSkills) != 0 {
		t.Errorf("aggregator dropped weft-sdlc skills: %v", wantSDLCSkills)
	}

	wantSDLCCmds := map[string]bool{"plan": true, "spike": true, "skeleton": true}
	for _, c := range merged.SlashCommands {
		if c.SourcePlugin == "weft-sdlc" {
			delete(wantSDLCCmds, c.SourceID)
		}
	}
	if len(wantSDLCCmds) != 0 {
		t.Errorf("aggregator dropped weft-sdlc slash commands: %v", wantSDLCCmds)
	}
}

func equalStrSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
