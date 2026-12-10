package install

import (
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/plugin/assets"
)

// Native `.agents/skills/<stem>/SKILL.md` installer for codex.
//
// Codex 0.94.0 (rust-v0.94.0, openai/codex#10317) introduced reading
// skills from `.agents/skills/<name>/SKILL.md` directories. This file
// implements the directory-per-skill writer that's selected when the
// installed codex CLI version is >= 0.94.0; the legacy marker-block
// writer in codex_assets.go remains the fallback for older versions
// or when codex is absent from PATH.
//
// Migration: when the previous run used the marker block (the index
// has an AssetTypeAgentsMDBlock entry) and the current run has native
// support, the planner emits an AssetRemoval against AGENTS.md so the
// existing ApplyAssets stripCodexBlock logic drains the block, plus
// the native AssetTypeSkill writes for each desired skill. User content
// above and below the marker block is preserved by stripCodexBlock.

// nativeSkillsRoot returns the absolute `<root>/.agents/skills` path
// that owns this scope's SKILL.md tree. User scope nests under
// `~/.codex/.agents/skills` (matching codex's personal-skill loading
// paths added in 0.95.0); project scope uses `<repo>/.agents/skills`.
func (c *codexInstaller) nativeSkillsRoot(ctx AssetContext) (string, error) {
	switch ctx.Scope {
	case ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".codex", ".agents", "skills"), nil
	case ScopeProject:
		if ctx.ProjectRoot == "" {
			return "", fmt.Errorf("project scope requires a project root")
		}
		return filepath.Join(ctx.ProjectRoot, ".agents", "skills"), nil
	default:
		return "", fmt.Errorf("unknown scope %q", ctx.Scope)
	}
}

// planNativeSkills computes Writes/Removals for the native dir layout
// and additionally schedules migration from the legacy marker block
// (if prevIdx has one). Mutates plan in place.
//
// Migration policy: when the marker block exists in prevIdx and has
// drifted on disk, the migration is REFUSED — plan.Drift carries the
// marker-block entry, no native writes are emitted, and the next run
// re-evaluates the migration. This keeps the operator in control of an
// AGENTS.md they have edited; the --force flag is the explicit opt-in
// to clobber that state.
func (c *codexInstaller) planNativeSkills(
	plan *AssetPlan,
	ctx AssetContext,
	prevIdx *ManagedIndex,
	agentsPath string,
	readSourceFile func(plugin, path string) ([]byte, error),
) error {
	skillsRoot, err := c.nativeSkillsRoot(ctx)
	if err != nil {
		return err
	}

	// Step 1: schedule marker-block migration if prevIdx still has one.
	// This MUST come before the native writes so an apply replays in
	// the correct order: drain marker block first, then write native.
	migrationDriftSkipped, err := c.planMarkerBlockMigration(plan, prevIdx, agentsPath, ctx.Force)
	if err != nil {
		return err
	}
	if migrationDriftSkipped != nil {
		c.recordRefusedMigration(plan, prevIdx, *migrationDriftSkipped)
		return nil
	}

	// Step 2: index previous AssetTypeSkill entries by path. Marker-block
	// entries are deliberately excluded — they were handled in step 1.
	prevByPath := make(map[string]IndexEntry, len(prevIdx.Entries))
	for _, e := range prevIdx.Entries {
		if e.AssetType == AssetTypeSkill {
			prevByPath[e.Path] = e
		}
	}

	// Step 3: emit Writes for each desired skill.
	desiredPaths, err := c.planNativeSkillWrites(plan, ctx, prevByPath, skillsRoot, readSourceFile)
	if err != nil {
		return err
	}

	// Step 4: emit Removals for previously-managed skills no longer in
	// the desired set. Drift on a missing source refuses removal under
	// the same policy as the claude-code adapter.
	return c.planNativeSkillRemovals(plan, prevByPath, desiredPaths, ctx.Force)
}

// recordRefusedMigration is the bookkeeping helper for the
// "marker-block drifted, --force not set" branch: capture the drift
// entry, and preserve every prevIdx entry (both block and any partially
// migrated native skills) into NewIndex so the next run can resume.
func (c *codexInstaller) recordRefusedMigration(plan *AssetPlan, prevIdx *ManagedIndex, drift AssetDriftSkipped) {
	plan.Drift = append(plan.Drift, drift)
	for _, e := range prevIdx.Entries {
		if e.AssetType == AssetTypeAgentsMDBlock || e.AssetType == AssetTypeSkill {
			plan.NewIndex.Entries = append(plan.NewIndex.Entries, e)
		}
	}
}

// planNativeSkillWrites emits one AssetWrite per skill targeting codex.
// Returns the set of desired paths so the removal pass can compute the
// diff. Drift detection + write decision delegates to
// claudeCodePlanWrite (which is type-agnostic over IndexEntry).
func (c *codexInstaller) planNativeSkillWrites(
	plan *AssetPlan,
	ctx AssetContext,
	prevByPath map[string]IndexEntry,
	skillsRoot string,
	readSourceFile func(plugin, path string) ([]byte, error),
) (map[string]struct{}, error) {
	skills := c.collectTargetingSkills(ctx)
	desiredPaths := make(map[string]struct{}, len(skills))
	for _, s := range skills {
		path, err := safeJoinUnder(skillsRoot, s.InstallFilename, "SKILL.md")
		if err != nil {
			return nil, err
		}
		bodyBytes, err := renderCodexNativeSkill(s, readSourceFile)
		if err != nil {
			return nil, err
		}
		desiredPaths[path] = struct{}{}
		entry := IndexEntry{
			Path:         path,
			AssetType:    AssetTypeSkill,
			SourcePlugin: s.SourcePlugin,
			SourceID:     s.SourceID,
			ContentHash:  hashContent(bodyBytes),
		}
		if err := claudeCodePlanWrite(plan, prevByPath, entry, bodyBytes, ctx.Force); err != nil {
			return nil, err
		}
	}
	return desiredPaths, nil
}

// planNativeSkillRemovals emits AssetRemovals for previously-managed
// skill paths no longer in desiredPaths. Drift on a missing source is
// treated identically to the claude-code adapter: refuse to delete a
// user-edited file unless ctx.Force overrides.
func (c *codexInstaller) planNativeSkillRemovals(
	plan *AssetPlan,
	prevByPath map[string]IndexEntry,
	desiredPaths map[string]struct{},
	force bool,
) error {
	for path, prev := range prevByPath {
		if _, keep := desiredPaths[path]; keep {
			continue
		}
		drift, ok, err := classifyDrift(prev, "", force)
		if err != nil {
			return err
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
	return nil
}

// planMarkerBlockMigration looks for a prevIdx AssetTypeAgentsMDBlock
// entry. If present and not drifted (or --force overrides), it emits an
// AssetRemoval for the AGENTS.md block — ApplyAssets will run
// stripCodexBlock to drain the block while preserving user content
// above and below.
//
// Returns the skipped-drift entry when migration is refused so the
// caller can append to plan.Drift after the desired-skill-set is built
// (so drift sorts cleanly with any per-skill drift entries).
func (c *codexInstaller) planMarkerBlockMigration(
	plan *AssetPlan,
	prevIdx *ManagedIndex,
	agentsPath string,
	force bool,
) (*AssetDriftSkipped, error) {
	var blockEntry *IndexEntry
	for i := range prevIdx.Entries {
		if prevIdx.Entries[i].AssetType == AssetTypeAgentsMDBlock {
			blockEntry = &prevIdx.Entries[i]
			break
		}
	}
	if blockEntry == nil {
		return nil, nil
	}
	// Build a single-entry index for codexDriftCheck which expects
	// Entries[0] to be the block.
	subIdx := &ManagedIndex{Entries: []IndexEntry{*blockEntry}}
	drift, ok, err := codexDriftCheck(agentsPath, subIdx, force)
	if err != nil {
		return nil, err
	}
	if !ok {
		// Migration refused — leave the block + index entry in place;
		// the operator can re-run with --force.
		return &drift, nil
	}
	plan.Removals = append(plan.Removals, AssetRemoval{
		Path:   agentsPath,
		Reason: "migration to native .agents/skills/ layout — drain marker block",
		Entry:  *blockEntry,
	})
	return nil, nil
}

// renderCodexNativeSkill renders one MergedSkill into the bytes that
// `<root>/.agents/skills/<stem>/SKILL.md` should contain. Codex
// requires `name` and `description` in YAML frontmatter; we always
// re-emit fresh frontmatter (mirroring the cursor adapter's policy)
// because the source ships claude-code-style frontmatter and there's
// no win in passing it through.
//
// The two-pass hash-stamping strategy from finalizeWithProvenance is
// reused so the provenance comment carries a self-verifying short
// hash of the final bytes.
func renderCodexNativeSkill(s *assets.MergedSkill, readSourceFile func(plugin, path string) ([]byte, error)) ([]byte, error) {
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
