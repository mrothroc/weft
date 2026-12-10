package install

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/internal/plugin/assets"
)

// renderClaudeCodeSkill renders one MergedSkill into the bytes that
// `<root>/.claude/skills/<stem>/SKILL.md` should contain. We always
// synthesize frontmatter from the merged manifest metadata so the
// installed file is portable across Agent Skills harnesses: `name`
// matches the final install stem and `description` is one physical
// line. The source frontmatter is stripped from the body.
func renderClaudeCodeSkill(s *assets.MergedSkill, readSourceFile func(plugin, path string) ([]byte, error)) ([]byte, error) {
	src, err := readSourceFile(s.SourcePlugin, s.Path)
	if err != nil {
		return nil, fmt.Errorf("read skill %s/%s from %s: %w", s.SourcePlugin, s.SourceID, s.Path, err)
	}
	_, body := splitFrontmatter(src)
	fm := []byte(synthesizeAgentSkillFrontmatter(s))
	header := provenanceHeader{
		SourcePlugin:  s.SourcePlugin,
		SourceID:      s.SourceID,
		RequestedStem: s.RequestedInstallStem,
		FinalStem:     s.InstallFilename,
	}
	return finalizeWithProvenance(fm, body, header), nil
}

// renderClaudeCodeSlashCommand renders one MergedSlashCommand. Same
// pass-through-or-synthesize policy as skills.
func renderClaudeCodeSlashCommand(c *assets.MergedSlashCommand, readSourceFile func(plugin, path string) ([]byte, error)) ([]byte, error) {
	src, err := readSourceFile(c.SourcePlugin, c.Path)
	if err != nil {
		return nil, fmt.Errorf("read slash command %s/%s from %s: %w", c.SourcePlugin, c.SourceID, c.Path, err)
	}
	fm, body := splitFrontmatter(src)
	if len(fm) == 0 {
		fm = []byte(synthesizeClaudeCodeSlashCommandFrontmatter(c))
	}
	header := provenanceHeader{
		SourcePlugin:  c.SourcePlugin,
		SourceID:      c.SourceID,
		RequestedStem: c.Command,
		FinalStem:     c.Command,
	}
	return finalizeWithProvenance(fm, body, header), nil
}

func synthesizeClaudeCodeSlashCommandFrontmatter(c *assets.MergedSlashCommand) string {
	desc := strings.TrimSpace(c.Description)
	if desc == "" {
		desc = strings.TrimSpace(c.Title)
	}
	if desc == "" {
		desc = fmt.Sprintf("Slash command /%s contributed by %s.", c.Command, c.SourcePlugin)
	}
	return fmt.Sprintf("description: %s\n", escapeYAMLString(desc))
}

// synthesizeAgentSkillFrontmatter emits the Agent Skills open-standard
// required fields in a harness-friendly form. In particular,
// description is normalized to a single physical line because some
// harness loaders are stricter than a full YAML parser.
func synthesizeAgentSkillFrontmatter(s *assets.MergedSkill) string {
	desc := normalizedSkillDescription(s)
	return fmt.Sprintf("name: %s\ndescription: %s\n", s.InstallFilename, escapeYAMLString(desc))
}

func normalizedSkillDescription(s *assets.MergedSkill) string {
	desc := strings.TrimSpace(s.Description)
	if desc == "" {
		desc = strings.TrimSpace(s.Title)
	}
	if desc == "" {
		desc = fmt.Sprintf("Skill %s contributed by %s.", s.SourceID, s.SourcePlugin)
	}
	// YAML folded scalars and hand-wrapped source descriptions can
	// leave embedded newlines/tabs. Collapse all whitespace runs so the
	// installed frontmatter stays single-line and deterministic.
	desc = strings.Join(strings.Fields(desc), " ")
	const maxDescriptionRunes = 1024
	rs := []rune(desc)
	if len(rs) > maxDescriptionRunes {
		desc = string(rs[:maxDescriptionRunes])
	}
	return desc
}

// escapeYAMLString quotes a YAML string literal when it contains
// characters that would change parsing (colons, leading dashes, hashes).
// Conservative — we always quote multi-line or specials.
func escapeYAMLString(s string) string {
	if strings.ContainsAny(s, ":#\n\r&*!|>'\"%@`") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, " ") {
		// Escape backslashes and double quotes for double-quoted YAML.
		s = strings.ReplaceAll(s, "\\", "\\\\")
		s = strings.ReplaceAll(s, "\"", "\\\"")
		s = strings.ReplaceAll(s, "\n", "\\n")
		return "\"" + s + "\""
	}
	return s
}

// finalizeWithProvenance is a two-pass renderer: render once with a
// placeholder hash to compute the real content hash, then render again
// embedding the truncated hash so the comment matches what's on disk.
//
// We write the hash AFTER the provenance line is finalized so the file
// is self-describing — operators can grep for `hash=sha256:` and verify
// the bytes match without consulting the index.
func finalizeWithProvenance(frontmatter, body []byte, header provenanceHeader) []byte {
	// Pass 1: compute hash with empty hash field so it's stable.
	header.ContentHashShort = "sha256:000000000000"
	pass1 := renderWithProvenance(frontmatter, body, header)
	// Pass 2: replace the placeholder with the actual short hash.
	full := hashContent(pass1)
	header.ContentHashShort = shortHash(full)
	return renderWithProvenance(frontmatter, body, header)
}
