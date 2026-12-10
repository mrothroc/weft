package weftplatform

import (
	"testing"

	"wefthq.dev/weft/internal/testutil/assetplugin"
)

// expectedSkillIDs locks the platform skill set. Adding a skill here
// also requires adding the file under skills/ and the matching entry in
// plugin.yaml — the shared assertions below fail loudly until all three
// are in sync.
var expectedSkillIDs = []string{
	"custom-workflow",
	"gate-authoring",
	"plugin-authoring",
}

// TestManifestYAML_Parses guarantees the bundled plugin.yaml is
// syntactically valid and satisfies the Phase 2 bundle.skills[] rules.
// Without this check, a typo in plugin.yaml would only surface at
// startup of the host binary; the failure here would be much louder.
func TestManifestYAML_Parses(t *testing.T) {
	assetplugin.AssertManifest(t, ManifestYAML, assetplugin.ManifestSpec{
		Name:     "weft-platform",
		SkillIDs: expectedSkillIDs,
	})
}

// TestPluginFS_ContainsSkillBodies asserts the embedded filesystem
// surfaces each declared skill markdown so Phase 4 / Phase 5 install
// pipelines can read them via PluginFS without disk access.
func TestPluginFS_ContainsSkillBodies(t *testing.T) {
	assetplugin.AssertSkillBodies(t, PluginFS, expectedSkillIDs)
}

// TestSkillsFS_OnlyContainsSkills locks the narrow surface of
// SkillsFS so adding a non-skill markdown to the skills/ dir later is
// caught before it accidentally ships into AI-client skill
// directories.
func TestSkillsFS_OnlyContainsSkills(t *testing.T) {
	assetplugin.AssertMarkdownOnlyDir(t, SkillsFS, "skills", len(expectedSkillIDs))
}
