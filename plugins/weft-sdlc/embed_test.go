package weftsdlc

import (
	"slices"
	"testing"

	"wefthq.dev/weft/internal/testutil/assetplugin"
)

// expectedSkillIDs and expectedCommandIDs lock the SDLC skill set
// and slash-command set. Adding a skill or command here also requires
// adding the file under skills/ or commands/ and the matching entry in
// plugin.yaml — the parsing and FS tests below will fail loudly until
// all three are in sync.
var (
	expectedSkillIDs = []string{
		"plan-structure",
		"walking-skeleton-vs-spike",
		"tdd-cycle",
		"brainstorming",
		"objective-verification",
		"anti-patterns",
		"systematic-debugging",
		"coordinator-task-discipline",
		"plan-breakdown",
		"plan-review-burndown",
		"agent-dispatch-burndown",
		"code-review-burndown",
		"test-verification-burndown",
		"deploy-ceremony",
		"deploy-verification",
		"first-use",
	}
	expectedCommandIDs = []string{
		"plan",
		"spike",
		"skeleton",
	}
	wantAllClientSkills = map[string]bool{
		"coordinator-task-discipline": true,
		"plan-breakdown":              true,
		"plan-review-burndown":        true,
		"agent-dispatch-burndown":     true,
		"code-review-burndown":        true,
		"test-verification-burndown":  true,
		"deploy-ceremony":             true,
		"deploy-verification":         true,
	}
)

// TestManifestYAML_Parses guarantees the bundled plugin.yaml is
// syntactically valid and satisfies the Phase 2 bundle.skills[] /
// bundle.slash_commands[] rules. The shared helper covers the common
// asset-plugin shape (parse, name, IDs, paths, descriptions); the
// SDLC-specific contracts (target clients, tags, command tokens) are
// asserted here.
func TestManifestYAML_Parses(t *testing.T) {
	m := assetplugin.AssertManifest(t, ManifestYAML, assetplugin.ManifestSpec{
		Name:       "weft-sdlc",
		SkillIDs:   expectedSkillIDs,
		CommandIDs: expectedCommandIDs,
	})

	for _, s := range m.Bundle.Skills {
		if wantAllClientSkills[s.ID] {
			wantClients := []string{"claude-code", "codex", "gemini", "opencode", "pi"}
			if !slices.Equal(s.TargetClients, wantClients) {
				t.Errorf("%s target_clients = %v, want %v", s.ID, s.TargetClients, wantClients)
			}
		}
		if s.ID == "coordinator-task-discipline" {
			wantTags := []string{"sdlc", "coordinator", "discipline"}
			if !slices.Equal(s.Tags, wantTags) {
				t.Errorf("coordinator-task-discipline tags = %v, want %v", s.Tags, wantTags)
			}
		}
	}

	for _, c := range m.Bundle.SlashCommands {
		if c.ID != c.Command {
			t.Errorf("slash command id=%q command=%q: weft-sdlc keeps id == command for unambiguous diagnostics", c.ID, c.Command)
		}
	}
}

// TestPluginFS_ContainsSkillBodies asserts the embedded filesystem
// surfaces each declared skill markdown so Phase 4 / Phase 5 install
// pipelines can read them via PluginFS without disk access.
func TestPluginFS_ContainsSkillBodies(t *testing.T) {
	assetplugin.AssertSkillBodies(t, PluginFS, expectedSkillIDs)
}

// TestPluginFS_ContainsCommandBodies asserts each declared slash
// command markdown is readable from the embedded FS.
func TestPluginFS_ContainsCommandBodies(t *testing.T) {
	assetplugin.AssertCommandBodies(t, PluginFS, expectedCommandIDs)
}

// TestSkillsFS_OnlyContainsSkills locks the narrow surface of SkillsFS
// so adding a non-skill markdown to the skills/ dir later is caught
// before it accidentally ships into AI-client skill directories.
func TestSkillsFS_OnlyContainsSkills(t *testing.T) {
	assetplugin.AssertMarkdownOnlyDir(t, SkillsFS, "skills", len(expectedSkillIDs))
}

// TestCommandsFS_OnlyContainsCommands locks the slash-command surface
// the same way SkillsFS is locked.
func TestCommandsFS_OnlyContainsCommands(t *testing.T) {
	assetplugin.AssertMarkdownOnlyDir(t, CommandsFS, "commands", len(expectedCommandIDs))
}
