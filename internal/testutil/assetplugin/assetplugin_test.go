package assetplugin_test

import (
	"testing"
	"testing/fstest"

	"wefthq.dev/weft/internal/testutil/assetplugin"
)

const sampleManifest = `name: sample-asset
version: 0.1.0
transport: stdio
binary: sample
bundle:
  skills:
    - id: alpha-skill
      path: skills/alpha-skill.md
      title: "Alpha skill"
      description: "Helps with alpha things."
  slash_commands:
    - id: alpha
      path: commands/alpha.md
      command: alpha
`

var sampleFS = fstest.MapFS{
	"skills/alpha-skill.md": &fstest.MapFile{Data: []byte("---\nname: alpha-skill\ndescription: Helps with alpha things.\n---\nBody.\n")},
	"commands/alpha.md":     &fstest.MapFile{Data: []byte("Run the alpha flow.\n")},
}

func TestAssertManifest_HappyPath(t *testing.T) {
	m := assetplugin.AssertManifest(t, []byte(sampleManifest), assetplugin.ManifestSpec{
		Name:       "sample-asset",
		SkillIDs:   []string{"alpha-skill"},
		CommandIDs: []string{"alpha"},
	})
	if m == nil {
		t.Fatal("AssertManifest returned nil manifest")
	}
	if m.Bundle == nil || len(m.Bundle.Skills) != 1 {
		t.Fatalf("returned manifest bundle = %+v, want 1 skill", m.Bundle)
	}
}

func TestAssertSkillAndCommandBodies_HappyPath(t *testing.T) {
	assetplugin.AssertSkillBodies(t, sampleFS, []string{"alpha-skill"})
	assetplugin.AssertCommandBodies(t, sampleFS, []string{"alpha"})
}

func TestAssertMarkdownOnlyDir_HappyPath(t *testing.T) {
	assetplugin.AssertMarkdownOnlyDir(t, sampleFS, "skills", 1)
	assetplugin.AssertMarkdownOnlyDir(t, sampleFS, "commands", 1)
}
