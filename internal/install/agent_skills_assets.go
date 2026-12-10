package install

import (
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/plugin/assets"
)

// Agent Skills open-standard asset helpers shared by clients whose
// native skill surface is a directory tree of <name>/SKILL.md files.

func planAgentSkillDirectoryAssets(
	client string,
	ctx AssetContext,
	indexPath string,
	skillsRoot string,
	readSourceFile func(plugin, path string) ([]byte, error),
) (*AssetPlan, error) {
	prevIdx, err := readManagedIndex(indexPath)
	if err != nil {
		return nil, err
	}
	prevByPath := indexByPath(prevIdx)
	plan := newAssetPlanShell(client, ctx.Scope, indexPath, ctx.WeftVersion)

	desiredPaths := make(map[string]struct{})
	for i := range ctx.Merged.Skills {
		s := &ctx.Merged.Skills[i]
		if !targetClientMatches(client, s.TargetClients) {
			continue
		}
		path, err := safeJoinUnder(skillsRoot, s.InstallFilename, "SKILL.md")
		if err != nil {
			return nil, err
		}
		bytes, err := renderOpenStandardSkill(s, readSourceFile)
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

	for i := range ctx.Merged.SlashCommands {
		cmd := &ctx.Merged.SlashCommands[i]
		if !targetClientMatches(client, cmd.TargetClients) {
			continue
		}
		plan.Skipped = append(plan.Skipped, AssetSkipped{
			SourcePlugin: cmd.SourcePlugin,
			SourceID:     cmd.SourceID,
			AssetType:    AssetTypeSlashCommand,
			Reason:       fmt.Sprintf("%s: slash-command assets are not wired for this client", client),
		})
	}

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

func renderOpenStandardSkill(s *assets.MergedSkill, readSourceFile func(plugin, path string) ([]byte, error)) ([]byte, error) {
	src, err := readSourceFile(s.SourcePlugin, s.Path)
	if err != nil {
		return nil, fmt.Errorf("read skill %s/%s from %s: %w", s.SourcePlugin, s.SourceID, s.Path, err)
	}
	_, body := splitFrontmatter(src)
	header := provenanceHeader{
		SourcePlugin:  s.SourcePlugin,
		SourceID:      s.SourceID,
		RequestedStem: s.RequestedInstallStem,
		FinalStem:     s.InstallFilename,
	}
	return finalizeWithProvenance([]byte(synthesizeAgentSkillFrontmatter(s)), body, header), nil
}

// applyManagedAssetPlan is the shared apply step for managed-asset plans:
// writes go through atomicWrite, removals use os.Remove followed by
// pruneEmptyDirsUpTo, then the managed index is removed or rewritten.
// It is used by claude-code, cursor, gemini, and opencode; codex keeps its
// own ApplyAssets because of AGENTS.md block-stripping semantics.
func applyManagedAssetPlan(plan *AssetPlan) error {
	for _, w := range plan.Writes {
		if err := atomicWrite(w.Path, w.Bytes, w.Mode); err != nil {
			return fmt.Errorf("write %s: %w", w.Path, err)
		}
	}
	for _, r := range plan.Removals {
		if err := os.Remove(r.Path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", r.Path, err)
		}
		_ = pruneEmptyDirsUpTo(r.Path, plan.IndexPath)
	}
	if len(plan.NewIndex.Entries) == 0 && len(plan.Removals) > 0 && len(plan.Drift) == 0 {
		return removeManagedIndex(plan.IndexPath)
	}
	return writeManagedIndex(plan.IndexPath, plan.NewIndex)
}

func planAgentSkillDirectoryUninstall(client string, ctx AssetContext, indexPath string) (*AssetPlan, error) {
	prevIdx, err := readManagedIndex(indexPath)
	if err != nil {
		return nil, err
	}
	plan := newAssetPlanShell(client, ctx.Scope, indexPath, ctx.WeftVersion)
	for _, e := range prevIdx.Entries {
		drift, ok, err := classifyDrift(e, "", false)
		if err != nil {
			return nil, err
		}
		if !ok {
			plan.Drift = append(plan.Drift, drift)
			plan.NewIndex.Entries = append(plan.NewIndex.Entries, e)
			continue
		}
		plan.Removals = append(plan.Removals, AssetRemoval{
			Path:   e.Path,
			Reason: "uninstall",
			Entry:  e,
		})
	}
	stableSortPlan(plan)
	return plan, nil
}

func userHomeJoin(rel ...string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	parts := append([]string{home}, rel...)
	return filepath.Join(parts...), nil
}
