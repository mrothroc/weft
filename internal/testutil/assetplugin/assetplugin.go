// Package assetplugin provides shared assertion helpers for asset-only
// plugin packages (plugins that embed a plugin.yaml manifest plus
// skill/command markdown via go:embed). The per-plugin embed tests pass
// their own expected IDs and constants in; nothing plugin-specific
// lives here.
//
// The package is a non-test package (it must be importable from more
// than one plugin's _test files) but is test-support only: it is never
// imported by production code.
package assetplugin

import (
	"io/fs"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// ManifestSpec declares what a plugin's embedded manifest must contain.
// SkillIDs and CommandIDs are exact sets: the manifest must declare
// every listed ID and nothing beyond the listed count.
type ManifestSpec struct {
	Name       string
	SkillIDs   []string
	CommandIDs []string
}

// AssertManifest parses manifestYAML and asserts the common asset-plugin
// manifest shape: the name matches, the bundle is present, every
// expected skill/slash-command ID is declared with a non-empty path,
// every skill has a description (AI clients match on description), and
// the declared counts equal the expected counts. It returns the parsed
// manifest so callers can layer plugin-specific assertions (target
// clients, tags, command tokens) on top.
func AssertManifest(t *testing.T, manifestYAML []byte, spec ManifestSpec) *plugin.Manifest {
	t.Helper()
	if len(manifestYAML) == 0 {
		t.Fatal("ManifestYAML is empty; the //go:embed directive is misconfigured")
	}
	m, err := plugin.ParseManifest(manifestYAML)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Name != spec.Name {
		t.Errorf("manifest.Name = %q, want %q", m.Name, spec.Name)
	}
	if m.Bundle == nil {
		t.Fatal("manifest.Bundle is nil; expected populated bundle")
	}

	if got, want := len(m.Bundle.Skills), len(spec.SkillIDs); got != want {
		t.Errorf("len(Bundle.Skills) = %d, want %d", got, want)
	}
	wantSkills := map[string]bool{}
	for _, id := range spec.SkillIDs {
		wantSkills[id] = true
	}
	for _, s := range m.Bundle.Skills {
		delete(wantSkills, s.ID)
		if s.Path == "" {
			t.Errorf("skill %q has empty path", s.ID)
		}
		if s.Description == "" {
			t.Errorf("skill %q has empty description; AI clients match on description", s.ID)
		}
	}
	if len(wantSkills) != 0 {
		t.Errorf("manifest missing skills: %v", wantSkills)
	}

	if got, want := len(m.Bundle.SlashCommands), len(spec.CommandIDs); got != want {
		t.Errorf("len(Bundle.SlashCommands) = %d, want %d", got, want)
	}
	wantCmds := map[string]bool{}
	for _, id := range spec.CommandIDs {
		wantCmds[id] = true
	}
	for _, c := range m.Bundle.SlashCommands {
		delete(wantCmds, c.ID)
		if c.Path == "" {
			t.Errorf("slash command %q has empty path", c.ID)
		}
		if c.Command == "" {
			t.Errorf("slash command %q has empty command token", c.ID)
		}
	}
	if len(wantCmds) != 0 {
		t.Errorf("manifest missing slash commands: %v", wantCmds)
	}

	return m
}

// AssertSkillBodies asserts that fsys serves skills/<id>.md for every id
// and that each body carries the YAML frontmatter keys AI clients
// require (`name:` and `description:`).
func AssertSkillBodies(t *testing.T, fsys fs.FS, skillIDs []string) {
	t.Helper()
	for _, id := range skillIDs {
		path := "skills/" + id + ".md"
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			t.Errorf("ReadFile(%s): %v", path, err)
			continue
		}
		body := string(data)
		if !strings.Contains(body, "name:") {
			t.Errorf("%s is missing YAML frontmatter `name:`", path)
		}
		if !strings.Contains(body, "description:") {
			t.Errorf("%s is missing YAML frontmatter `description:`", path)
		}
	}
}

// AssertCommandBodies asserts that fsys serves a non-empty
// commands/<id>.md for every id.
func AssertCommandBodies(t *testing.T, fsys fs.FS, commandIDs []string) {
	t.Helper()
	for _, id := range commandIDs {
		path := "commands/" + id + ".md"
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			t.Errorf("ReadFile(%s): %v", path, err)
			continue
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			t.Errorf("%s is empty", path)
		}
	}
}

// AssertMarkdownOnlyDir locks a narrow embedded directory surface: dir
// must contain exactly wantCount entries, all flat markdown files. Asset
// pipelines copy these directories verbatim into AI-client skill or
// command directories, so a stray non-markdown file or nested directory
// would ship to every client.
func AssertMarkdownOnlyDir(t *testing.T, fsys fs.FS, dir string, wantCount int) {
	t.Helper()
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	if len(entries) != wantCount {
		t.Errorf("len(%s entries) = %d, want %d", dir, len(entries), wantCount)
	}
	for _, e := range entries {
		if e.IsDir() {
			t.Errorf("unexpected nested directory in %s/: %s", dir, e.Name())
		}
		if !strings.HasSuffix(e.Name(), ".md") {
			t.Errorf("non-markdown file in %s/: %s", dir, e.Name())
		}
	}
}
