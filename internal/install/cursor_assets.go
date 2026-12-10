package install

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/internal/plugin/assets"
)

// Cursor asset adapter.
//
// Cursor reads "rules" from `<root>/.cursor/rules/<stem>.mdc`. The
// `.mdc` format is markdown with YAML frontmatter; the canonical fields
// are `description` (required, used for relevance matching) and the
// optional `globs` and `alwaysApply`. We synthesize a fresh frontmatter
// rather than passing through the source skill's frontmatter (the
// source ships claude-code's `name` field which Cursor ignores; cleaner
// to emit only what cursor consumes).
//
// Slash commands are skipped with a recorded warning. Cursor v0.45+
// has a "skills" surface that uses `disable-model-invocation: true` to
// emulate slash-command semantics, but that surface is in flux — we
// defer it to a follow-up rather than ship a moving target.

func (c *cursorInstaller) assetRoot(ctx AssetContext) (string, error) {
	switch ctx.Scope {
	case ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".cursor"), nil
	case ScopeProject:
		if ctx.ProjectRoot == "" {
			return "", fmt.Errorf("project scope requires a project root")
		}
		return filepath.Join(ctx.ProjectRoot, ".cursor"), nil
	default:
		return "", fmt.Errorf("unknown scope %q", ctx.Scope)
	}
}

func (c *cursorInstaller) ManagedIndexPath(ctx AssetContext) (string, error) {
	root, err := c.assetRoot(ctx)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, managedIndexFilename), nil
}

func (c *cursorInstaller) PlanAssets(
	ctx AssetContext,
	readSourceFile func(plugin, path string) ([]byte, error),
) (*AssetPlan, error) {
	root, err := c.assetRoot(ctx)
	if err != nil {
		return nil, err
	}
	indexPath, err := c.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}

	prevIdx, err := readManagedIndex(indexPath)
	if err != nil {
		return nil, err
	}
	prevByPath := indexByPath(prevIdx)

	plan := &AssetPlan{
		Client:    c.Name(),
		Scope:     ctx.Scope,
		IndexPath: indexPath,
		NewIndex: &ManagedIndex{
			SchemaVersion: ManagedIndexSchemaVersion,
			WeftVersion:   ctx.WeftVersion,
			Client:        c.Name(),
			Scope:         string(ctx.Scope),
		},
	}

	desiredPaths := make(map[string]struct{})

	// Skills.
	for i := range ctx.Merged.Skills {
		s := &ctx.Merged.Skills[i]
		if !targetClientMatches(c.Name(), s.TargetClients) {
			continue
		}
		path, err := safeJoinUnder(root, "rules", s.InstallFilename+".mdc")
		if err != nil {
			return nil, err
		}
		bytes, err := renderCursorRule(s, readSourceFile)
		if err != nil {
			return nil, err
		}
		desiredPaths[path] = struct{}{}
		entry := IndexEntry{
			Path:         path,
			AssetType:    AssetTypeSkill,
			SourcePlugin: s.SourcePlugin,
			SourceID:     s.SourceID,
			ContentHash:  hashContent(bytes),
		}
		if err := claudeCodePlanWrite(plan, prevByPath, entry, bytes, ctx.Force); err != nil {
			return nil, err
		}
	}

	// Slash commands: skip with warning.
	for i := range ctx.Merged.SlashCommands {
		cmd := &ctx.Merged.SlashCommands[i]
		if !targetClientMatches(c.Name(), cmd.TargetClients) {
			continue
		}
		plan.Skipped = append(plan.Skipped, AssetSkipped{
			SourcePlugin: cmd.SourcePlugin,
			SourceID:     cmd.SourceID,
			AssetType:    AssetTypeSlashCommand,
			Reason:       "cursor: slash commands are not yet wired (deferred)",
		})
	}

	// Removals.
	for path, prev := range prevByPath {
		if _, keep := desiredPaths[path]; keep {
			continue
		}
		drift, ok, err := classifyDrift(prev, "", ctx.Force)
		if err != nil {
			return nil, err
		}
		if !ok {
			plan.Drift = append(plan.Drift, drift)
			plan.NewIndex.Entries = append(plan.NewIndex.Entries, prev)
			continue
		}
		plan.Removals = append(plan.Removals, AssetRemoval{
			Path:   path,
			Reason: fmt.Sprintf("source %s/%s no longer present in active plugins", prev.SourcePlugin, prev.SourceID),
			Entry:  prev,
		})
	}

	stableSortPlan(plan)
	return plan, nil
}

// renderCursorRule produces a `.mdc` file for one MergedSkill.
//
// We do NOT pass through the source frontmatter — the source ships
// claude-code's `name` field, which cursor ignores; emitting it would
// be noise. Instead we synthesize a minimal `description` +
// `alwaysApply: false` frontmatter and append the source body.
func renderCursorRule(s *assets.MergedSkill, readSourceFile func(plugin, path string) ([]byte, error)) ([]byte, error) {
	src, err := readSourceFile(s.SourcePlugin, s.Path)
	if err != nil {
		return nil, fmt.Errorf("read skill %s/%s from %s: %w", s.SourcePlugin, s.SourceID, s.Path, err)
	}
	_, body := splitFrontmatter(src)
	// Source description preferred over Title; fall back to a sensible
	// default so the rule is still usefully indexed by Cursor.
	desc := strings.TrimSpace(s.Description)
	if desc == "" {
		desc = strings.TrimSpace(s.Title)
	}
	if desc == "" {
		desc = fmt.Sprintf("Skill %s contributed by %s.", s.SourceID, s.SourcePlugin)
	}
	fm := fmt.Sprintf("description: %s\nalwaysApply: false\n", escapeYAMLString(desc))
	header := provenanceHeader{
		SourcePlugin:  s.SourcePlugin,
		SourceID:      s.SourceID,
		RequestedStem: s.RequestedInstallStem,
		FinalStem:     s.InstallFilename,
	}
	return finalizeCursorWithProvenance([]byte(fm), body, header), nil
}

// finalizeCursorWithProvenance is the cursor-flavoured equivalent of
// finalizeWithProvenance. Same two-pass hash-stamping strategy.
func finalizeCursorWithProvenance(frontmatter, body []byte, header provenanceHeader) []byte {
	header.ContentHashShort = "sha256:000000000000"
	pass1 := renderWithProvenance(frontmatter, body, header)
	header.ContentHashShort = shortHash(hashContent(pass1))
	return renderWithProvenance(frontmatter, body, header)
}

func (c *cursorInstaller) ApplyAssets(plan *AssetPlan) error {
	return applyManagedAssetPlan(plan)
}

// PlanUninstall ignores ctx.Force; matches claude-code uninstall.
func (c *cursorInstaller) PlanUninstall(ctx AssetContext) (*AssetPlan, error) {
	indexPath, err := c.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}
	return planAgentSkillDirectoryUninstall(c.Name(), ctx, indexPath)
}
