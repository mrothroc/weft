package skill

import (
	"fmt"
	"log/slog"
	"os"
)

// PluginSkillInfo describes a plugin's skill.md location and metadata.
type PluginSkillInfo struct {
	PluginName string // name of the plugin
	Source     string // "project", "user", "embedded"
	SkillPath  string // absolute path to skill.md (used when reading from disk)
	Content    string // raw skill.md content (used when retrieved via meta/skill)
}

// SkillLoader loads and orders skill fragments from active plugins.
type SkillLoader struct {
	baseSkill *SkillFragment // core base skill (priority 0), always first
}

// NewSkillLoader creates a new SkillLoader.
func NewSkillLoader() *SkillLoader {
	return &SkillLoader{}
}

// SetBaseSkill sets the core base skill fragment. The base skill is always
// included first in the composed output regardless of other fragment priorities
// (it typically uses priority 0).
func (l *SkillLoader) SetBaseSkill(fragment *SkillFragment) {
	l.baseSkill = fragment
}

// LoadFromPlugins reads skill.md files from the given plugin paths, parses
// them, assigns source metadata, and returns all fragments including the base
// skill (if set). Fragments are returned in the order they should be composed
// (sorted by priority ascending via ComposeSkill).
//
// If a skill.md file does not exist or cannot be parsed, a warning is logged
// and the plugin is skipped rather than failing the entire operation.
func (l *SkillLoader) LoadFromPlugins(plugins []PluginSkillInfo) ([]SkillFragment, error) {
	var fragments []SkillFragment

	if l.baseSkill != nil {
		fragments = append(fragments, *l.baseSkill)
	}

	for _, p := range plugins {
		var data []byte
		if p.Content != "" {
			// Content provided directly (e.g., via meta/skill transport).
			data = []byte(p.Content)
		} else {
			var err error
			data, err = os.ReadFile(p.SkillPath)
			if err != nil {
				if os.IsNotExist(err) {
					slog.Warn("skill.md not found, skipping plugin",
						"plugin", p.PluginName,
						"path", p.SkillPath,
					)
				} else {
					slog.Warn("failed to read skill.md, skipping plugin",
						"plugin", p.PluginName,
						"path", p.SkillPath,
						"error", err,
					)
				}
				continue
			}
		}

		frag, err := ParseSkillFragment(data)
		if err != nil {
			slog.Warn("failed to parse skill.md frontmatter, skipping plugin",
				"plugin", p.PluginName,
				"path", p.SkillPath,
				"error", err,
			)
			continue
		}

		frag.PluginName = p.PluginName
		frag.Source = p.Source

		// If the fragment has no name from frontmatter, default to the plugin name.
		if frag.Name == "" {
			frag.Name = p.PluginName
		}

		fragments = append(fragments, *frag)
	}

	return fragments, nil
}

// LoadAndCompose loads all fragments from plugins and composes them into a
// single skill string. The base skill (if set) is always included.
// ComposeSkill handles the priority-based sorting.
func (l *SkillLoader) LoadAndCompose(plugins []PluginSkillInfo) (string, error) {
	fragments, err := l.LoadFromPlugins(plugins)
	if err != nil {
		return "", fmt.Errorf("loading skill fragments: %w", err)
	}

	return ComposeSkill(fragments), nil
}
