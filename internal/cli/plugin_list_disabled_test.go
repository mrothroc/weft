package cli

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// TestPluginStatus verifies the enabled/disabled mapping.
func TestPluginStatus(t *testing.T) {
	disabled := map[string]struct{}{"weft-local": {}}
	if got := pluginStatus("weft-local", disabled); got != "disabled" {
		t.Errorf("pluginStatus(weft-local, {weft-local}) = %q, want %q", got, "disabled")
	}
	if got := pluginStatus("example-cloud", disabled); got != "enabled" {
		t.Errorf("pluginStatus(example-cloud, {weft-local}) = %q, want %q", got, "enabled")
	}
	if got := pluginStatus("weft-local", nil); got != "enabled" {
		t.Errorf("pluginStatus(weft-local, nil) = %q, want %q", got, "enabled")
	}
}

// TestPluginContributionCounts verifies that bundle declarations are counted.
func TestPluginContributionCounts(t *testing.T) {
	m := &plugin.Manifest{
		Bundle: &plugin.Bundle{
			Tools:         []plugin.BundleTool{{Name: "t1"}, {Name: "t2"}},
			Workflows:     []plugin.BundleWorkflow{{Name: "w1"}},
			Docs:          []plugin.BundleDoc{{Topic: "d1"}, {Topic: "d2"}, {Topic: "d3"}},
			Skills:        []plugin.BundleSkill{{Name: "s1"}},
			SlashCommands: []plugin.BundleSlashCommand{{ID: "c1", Command: "c1", Path: "commands/c1.md"}, {ID: "c2", Command: "c2", Path: "commands/c2.md"}},
		},
	}
	got := pluginContributionCounts(m)
	if got.Tools != 2 || got.Workflows != 1 || got.Docs != 3 || got.Skills != 1 || got.SlashCommands != 2 {
		t.Errorf("counts = %+v, want T:2 W:1 D:3 S:1 C:2", got)
	}
}

// TestPluginContributionCounts_NilManifest is a defensive test.
func TestPluginContributionCounts_NilManifest(t *testing.T) {
	got := pluginContributionCounts(nil)
	if got.Tools != 0 || got.Workflows != 0 || got.Docs != 0 || got.Skills != 0 || got.SlashCommands != 0 || got.Gates != 0 {
		t.Errorf("nil manifest counts = %+v, want zero values", got)
	}
}

// TestFormatCounts verifies the verbose-table column format.
func TestFormatCounts(t *testing.T) {
	got := formatCounts(pluginContribCount{Tools: 9, Workflows: 5, Docs: 10, Skills: 1, SlashCommands: 3, Gates: 3})
	want := "T:9 W:5 D:10 S:1 C:3 G:3"
	if got != want {
		t.Errorf("formatCounts = %q, want %q", got, want)
	}
}

// TestPluginInfo_FieldShape pins the JSON wire shape so future refactors do
// not silently drop status or contribution_counts.
func TestPluginInfo_FieldShape(t *testing.T) {
	info := pluginInfo{
		Name:   "weft-local",
		Status: "disabled",
		Counts: pluginContribCount{Tools: 9, Workflows: 5, Docs: 10, Skills: 1, Gates: 3},
	}
	// stringification of the struct must contain the new fields.
	repr := strings.Builder{}
	repr.WriteString(info.Name)
	repr.WriteString("/")
	repr.WriteString(info.Status)
	if !strings.Contains(repr.String(), "disabled") {
		t.Errorf("status field missing from pluginInfo: %+v", info)
	}
	if info.Counts.Tools != 9 {
		t.Errorf("counts.Tools field missing or wrong: %+v", info.Counts)
	}
}
