// Package skill provides parsing and composition of skill fragments.
// A skill fragment is a markdown file with optional YAML frontmatter that
// contributes instructions to a composite skill document. Plugins each provide
// a skill.md fragment; the composition step merges them in priority order so
// that later (higher-priority) fragments take precedence for LLM instruction
// following ("last instruction wins").
package skill

import (
	"bytes"
	"fmt"

	"gopkg.in/yaml.v3"
)

// DefaultPriority is the default priority for fragments without an explicit
// priority in their frontmatter.
const DefaultPriority = 50

// SkillFragment represents a parsed skill.md file from a plugin.
type SkillFragment struct {
	Name        string // from frontmatter, or derived from plugin name
	Description string // from frontmatter
	Priority    int    // from frontmatter; higher = later in composite (default: 50)
	PluginName  string // plugin that contributed this fragment
	Source      string // "project", "user", "embedded"
	Content     string // markdown body (everything after frontmatter)
}

// frontmatter represents the YAML structure in the --- delimited header.
type frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Priority    *int   `yaml:"priority"`
}

// ParseSkillFragment parses a skill.md file with optional YAML frontmatter.
// Frontmatter is delimited by --- lines at the start of the file.
// If no frontmatter is present, the entire content is treated as the body
// with default values (priority=50, name="", description="").
func ParseSkillFragment(data []byte) (*SkillFragment, error) {
	frag := &SkillFragment{
		Priority: DefaultPriority,
	}

	if len(data) == 0 {
		return frag, nil
	}

	yamlData, body, hasFrontmatter := splitFrontmatter(data)
	if !hasFrontmatter {
		frag.Content = string(data)
		return frag, nil
	}

	var fm frontmatter
	if err := yaml.Unmarshal(yamlData, &fm); err != nil {
		return nil, fmt.Errorf("invalid YAML frontmatter: %w", err)
	}

	frag.Name = fm.Name
	frag.Description = fm.Description
	if fm.Priority != nil {
		frag.Priority = *fm.Priority
	}
	frag.Content = string(body)

	return frag, nil
}

// splitFrontmatter extracts YAML frontmatter from data.
// Returns the YAML bytes, the remaining body, and whether frontmatter was found.
func splitFrontmatter(data []byte) (yamlData []byte, body []byte, found bool) {
	// Frontmatter must start at the very beginning of the file with ---
	if !bytes.HasPrefix(data, []byte("---")) {
		return nil, nil, false
	}

	// Find the first newline after the opening ---
	firstNewline := bytes.IndexByte(data, '\n')
	if firstNewline == -1 {
		return nil, nil, false
	}

	// Find the closing --- delimiter
	rest := data[firstNewline+1:]
	closingIdx := -1
	offset := 0
	for offset < len(rest) {
		lineEnd := bytes.IndexByte(rest[offset:], '\n')
		var line []byte
		if lineEnd == -1 {
			line = rest[offset:]
		} else {
			line = rest[offset : offset+lineEnd]
		}

		trimmed := bytes.TrimRight(line, "\r")
		if bytes.Equal(trimmed, []byte("---")) {
			closingIdx = offset
			break
		}

		if lineEnd == -1 {
			break
		}
		offset += lineEnd + 1
	}

	if closingIdx == -1 {
		return nil, nil, false
	}

	yamlData = rest[:closingIdx]

	// Body starts after the closing --- line
	afterClosing := rest[closingIdx:]
	newlineAfterClosing := bytes.IndexByte(afterClosing, '\n')
	if newlineAfterClosing == -1 {
		// Nothing after the closing ---
		return yamlData, nil, true
	}
	body = afterClosing[newlineAfterClosing+1:]

	// Trim trailing empty body
	if len(body) == 0 {
		return yamlData, nil, true
	}

	return yamlData, body, true
}
