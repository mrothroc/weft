package install

import "fmt"

func (c *claudeCodeInstaller) PlanAssets(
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
		path, err := safeJoinUnder(root, "skills", s.InstallFilename, "SKILL.md")
		if err != nil {
			return nil, err
		}
		bytes, err := renderClaudeCodeSkill(s, readSourceFile)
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

	// Slash commands.
	for i := range ctx.Merged.SlashCommands {
		cmd := &ctx.Merged.SlashCommands[i]
		if !targetClientMatches(c.Name(), cmd.TargetClients) {
			continue
		}
		path, err := safeJoinUnder(root, "commands", cmd.Command+".md")
		if err != nil {
			return nil, err
		}
		bytes, err := renderClaudeCodeSlashCommand(cmd, readSourceFile)
		if err != nil {
			return nil, err
		}
		desiredPaths[path] = struct{}{}
		entry := IndexEntry{
			Path:         path,
			AssetType:    AssetTypeSlashCommand,
			SourcePlugin: cmd.SourcePlugin,
			SourceID:     cmd.SourceID,
			ContentHash:  hashContent(bytes),
		}
		if err := claudeCodePlanWrite(plan, prevByPath, entry, bytes, ctx.Force); err != nil {
			return nil, err
		}
	}

	if err := plan.planStop(root, ctx.Server, prevByPath, desiredPaths); err != nil {
		return nil, err
	}
	// Removals: previously-managed paths that aren't desired anymore.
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

// claudeCodePlanWrite is the per-entry planner for both skills and
// slash commands. It detects drift, decides whether the write is an
// add or an update, appends to the plan, and records the index entry
// either way (drift entries keep the OLD hash so the next run can
// re-detect the drift).
//
// When force=true, drift on a managed entry is overridden (the entry
// graduates to Writes with the prior on-disk hash logged). Drift on
// an UNMANAGED on-disk file (the destination already exists but the
// index doesn't claim it) is NOT overridden by force — that path is
// strictly user-authored and weft refuses to clobber it under any
// flag short of the user removing the file. Operators who want this
// can `rm` the file and re-run install.
func claudeCodePlanWrite(plan *AssetPlan, prevByPath map[string]IndexEntry, entry IndexEntry, bytes []byte, force bool) error {
	prev, hadPrev := prevByPath[entry.Path]
	if hadPrev {
		drift, ok, err := classifyDrift(prev, entry.ContentHash, force)
		if err != nil {
			return err
		}
		if !ok {
			plan.Drift = append(plan.Drift, drift)
			// Keep the old entry so the index continues to track it.
			plan.NewIndex.Entries = append(plan.NewIndex.Entries, prev)
			return nil
		}
		// In-index, no drift OR force overrode drift. We must consult
		// the on-disk hash to decide whether a write is necessary:
		//   - desired hash == on-disk hash: nothing to do (idempotent re-run).
		//   - desired hash != on-disk hash: emit a Write. This covers both
		//     (a) the canonical "content changed" path, and (b) the
		//     force-override-drift path where the index and desired hashes
		//     match but the on-disk file diverged — a write is the only
		//     way to reconcile.
		diskHash, err := readDiskHash(entry.Path)
		if err != nil {
			return err
		}
		if diskHash == entry.ContentHash {
			plan.NewIndex.Entries = append(plan.NewIndex.Entries, entry)
			return nil
		}
		plan.Writes = append(plan.Writes, AssetWrite{
			Path:     entry.Path,
			Bytes:    bytes,
			Mode:     0o644,
			Entry:    entry,
			IsUpdate: true,
		})
		plan.NewIndex.Entries = append(plan.NewIndex.Entries, entry)
		return nil
	}
	// Brand new path. If something is on disk that we didn't manage,
	// treat as drift (refuse to clobber a user-authored file). --force
	// does NOT override this — the file is not managed by weft, so we
	// have no recorded prior hash to compare against and no audit story
	// for what we'd overwrite.
	diskHash, err := readDiskHash(entry.Path)
	if err != nil {
		return err
	}
	if diskHash != "" {
		plan.Drift = append(plan.Drift, AssetDriftSkipped{
			Path:   entry.Path,
			Reason: "destination already exists and is not managed by weft",
			Entry:  entry,
		})
		// We do NOT add this entry to NewIndex — we never claimed it.
		return nil
	}
	plan.Writes = append(plan.Writes, AssetWrite{
		Path:  entry.Path,
		Bytes: bytes,
		Mode:  0o644,
		Entry: entry,
	})
	plan.NewIndex.Entries = append(plan.NewIndex.Entries, entry)
	return nil
}
