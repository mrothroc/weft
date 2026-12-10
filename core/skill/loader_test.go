package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeSkillFile creates a skill.md file in a temp directory and returns its path.
func writeSkillFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name, "skill.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func TestSkillPriorityOrdering(t *testing.T) {
	dir := t.TempDir()

	highPath := writeSkillFile(t, dir, "high-priority", `---
name: high-priority
priority: 90
---

High priority instructions.
`)
	medPath := writeSkillFile(t, dir, "med-priority", `---
name: med-priority
priority: 50
---

Medium priority instructions.
`)
	lowPath := writeSkillFile(t, dir, "low-priority", `---
name: low-priority
priority: 10
---

Low priority instructions.
`)

	loader := NewSkillLoader()
	plugins := []PluginSkillInfo{
		{PluginName: "high-priority", Source: "project", SkillPath: highPath},
		{PluginName: "med-priority", Source: "user", SkillPath: medPath},
		{PluginName: "low-priority", Source: "embedded", SkillPath: lowPath},
	}

	result, err := loader.LoadAndCompose(plugins)
	if err != nil {
		t.Fatalf("LoadAndCompose: %v", err)
	}

	// Verify order: low (10) < med (50) < high (90)
	lowIdx := strings.Index(result, "Low priority instructions.")
	medIdx := strings.Index(result, "Medium priority instructions.")
	highIdx := strings.Index(result, "High priority instructions.")

	if lowIdx == -1 || medIdx == -1 || highIdx == -1 {
		t.Fatalf("missing fragment content in result:\n%s", result)
	}

	if lowIdx >= medIdx {
		t.Errorf("low-priority (idx=%d) should appear before med-priority (idx=%d)", lowIdx, medIdx)
	}
	if medIdx >= highIdx {
		t.Errorf("med-priority (idx=%d) should appear before high-priority (idx=%d)", medIdx, highIdx)
	}
}

func TestSkillLoader_BaseSkillAlwaysFirst(t *testing.T) {
	dir := t.TempDir()

	pluginPath := writeSkillFile(t, dir, "plugin-a", `---
name: plugin-a
priority: 1
---

Plugin A content.
`)

	loader := NewSkillLoader()
	loader.SetBaseSkill(&SkillFragment{
		Name:     "core-base",
		Priority: 0,
		Source:   "embedded",
		Content:  "Base skill content.\n",
	})

	plugins := []PluginSkillInfo{
		{PluginName: "plugin-a", Source: "project", SkillPath: pluginPath},
	}

	result, err := loader.LoadAndCompose(plugins)
	if err != nil {
		t.Fatalf("LoadAndCompose: %v", err)
	}

	baseIdx := strings.Index(result, "Base skill content.")
	pluginIdx := strings.Index(result, "Plugin A content.")

	if baseIdx == -1 || pluginIdx == -1 {
		t.Fatalf("missing content in result:\n%s", result)
	}
	if baseIdx >= pluginIdx {
		t.Errorf("base skill (idx=%d) should appear before plugin (idx=%d)", baseIdx, pluginIdx)
	}
}

func TestSkillLoader_MissingSkillFileSkipped(t *testing.T) {
	dir := t.TempDir()

	existingPath := writeSkillFile(t, dir, "existing", `---
name: existing
priority: 50
---

Existing content.
`)

	loader := NewSkillLoader()
	plugins := []PluginSkillInfo{
		{PluginName: "missing", Source: "project", SkillPath: filepath.Join(dir, "nonexistent", "skill.md")},
		{PluginName: "existing", Source: "user", SkillPath: existingPath},
	}

	fragments, err := loader.LoadFromPlugins(plugins)
	if err != nil {
		t.Fatalf("LoadFromPlugins: %v", err)
	}

	if len(fragments) != 1 {
		t.Fatalf("got %d fragments, want 1", len(fragments))
	}
	if fragments[0].PluginName != "existing" {
		t.Errorf("fragment plugin = %q, want %q", fragments[0].PluginName, "existing")
	}
}

func TestSkillLoader_InvalidFrontmatterSkipped(t *testing.T) {
	dir := t.TempDir()

	invalidPath := writeSkillFile(t, dir, "invalid", `---
name: [broken yaml
  what: {
---

Body content.
`)

	validPath := writeSkillFile(t, dir, "valid", `---
name: valid-plugin
priority: 50
---

Valid content.
`)

	loader := NewSkillLoader()
	plugins := []PluginSkillInfo{
		{PluginName: "invalid", Source: "project", SkillPath: invalidPath},
		{PluginName: "valid", Source: "user", SkillPath: validPath},
	}

	fragments, err := loader.LoadFromPlugins(plugins)
	if err != nil {
		t.Fatalf("LoadFromPlugins: %v", err)
	}

	if len(fragments) != 1 {
		t.Fatalf("got %d fragments, want 1", len(fragments))
	}
	if fragments[0].PluginName != "valid" {
		t.Errorf("fragment plugin = %q, want %q", fragments[0].PluginName, "valid")
	}
}

func TestSkillLoader_EmptyPluginListReturnsBaseOnly(t *testing.T) {
	loader := NewSkillLoader()
	loader.SetBaseSkill(&SkillFragment{
		Name:     "core-base",
		Priority: 0,
		Source:   "embedded",
		Content:  "Base only.\n",
	})

	result, err := loader.LoadAndCompose(nil)
	if err != nil {
		t.Fatalf("LoadAndCompose: %v", err)
	}

	if !strings.Contains(result, "Base only.") {
		t.Errorf("result should contain base skill content, got:\n%s", result)
	}
}

func TestSkillLoader_EmptyPluginListNoBase(t *testing.T) {
	loader := NewSkillLoader()

	result, err := loader.LoadAndCompose(nil)
	if err != nil {
		t.Fatalf("LoadAndCompose: %v", err)
	}

	if result != "" {
		t.Errorf("expected empty result with no base and no plugins, got:\n%s", result)
	}
}

func TestSkillLoader_PluginNameDefaultsFromInfo(t *testing.T) {
	dir := t.TempDir()

	// skill.md without a name in frontmatter
	path := writeSkillFile(t, dir, "unnamed", `---
priority: 30
---

Unnamed plugin content.
`)

	loader := NewSkillLoader()
	plugins := []PluginSkillInfo{
		{PluginName: "my-plugin", Source: "user", SkillPath: path},
	}

	fragments, err := loader.LoadFromPlugins(plugins)
	if err != nil {
		t.Fatalf("LoadFromPlugins: %v", err)
	}

	if len(fragments) != 1 {
		t.Fatalf("got %d fragments, want 1", len(fragments))
	}
	if fragments[0].Name != "my-plugin" {
		t.Errorf("Name = %q, want %q (should default from PluginName)", fragments[0].Name, "my-plugin")
	}
	if fragments[0].Source != "user" {
		t.Errorf("Source = %q, want %q", fragments[0].Source, "user")
	}
}
