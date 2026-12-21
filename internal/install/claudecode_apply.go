package install

import (
	"os"
	"path/filepath"
	"sort"
)

func (c *claudeCodeInstaller) ApplyAssets(plan *AssetPlan) error {
	if plan.stop != nil {
		return plan.applyStop()
	}
	return applyManagedAssetPlan(plan)
}

// PlanUninstall ignores ctx.Force — uninstall is destructive of weft
// content (it removes managed files); preserving the original uninstall
// drift policy avoids tying two distinct flags to the same code path.
func (c *claudeCodeInstaller) PlanUninstall(ctx AssetContext) (*AssetPlan, error) {
	indexPath, err := c.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}
	plan, err := planAgentSkillDirectoryUninstall(c.Name(), ctx, indexPath)
	if err != nil {
		return nil, err
	}
	for _, r := range plan.Removals {
		if r.Entry.AssetType == "stop_hook" {
			plan.stop = &stopHook{previous: r.Entry, path: r.Path}
		}
	}
	return plan, nil
}

// stableSortPlan sorts every slice in the plan so two equivalent plans
// produce byte-identical dry-run output.
func stableSortPlan(p *AssetPlan) {
	sort.SliceStable(p.Writes, func(i, j int) bool { return p.Writes[i].Path < p.Writes[j].Path })
	sort.SliceStable(p.Removals, func(i, j int) bool { return p.Removals[i].Path < p.Removals[j].Path })
	sort.SliceStable(p.Drift, func(i, j int) bool { return p.Drift[i].Path < p.Drift[j].Path })
	sort.SliceStable(p.Skipped, func(i, j int) bool {
		if p.Skipped[i].SourcePlugin != p.Skipped[j].SourcePlugin {
			return p.Skipped[i].SourcePlugin < p.Skipped[j].SourcePlugin
		}
		return p.Skipped[i].SourceID < p.Skipped[j].SourceID
	})
	if p.NewIndex != nil {
		sortIndexEntries(p.NewIndex.Entries)
	}
}

// pruneEmptyDirsUpTo deletes empty parent directories of removedFile,
// stopping when it hits a directory that still contains other files
// (e.g. the index file, sibling user-authored files, or the project
// root). Used after Removals to keep `.claude/skills/` from leaving an
// empty husk after the last skill is uninstalled.
//
// stopMarker is a sibling path (the index path) used to determine the
// owning directory; we never prune above that directory's parent.
func pruneEmptyDirsUpTo(removedFile, stopMarker string) error {
	dir := filepath.Dir(removedFile)
	stopParent := filepath.Dir(stopMarker)
	for {
		if dir == "" || dir == "/" || dir == "." {
			return nil
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				dir = filepath.Dir(dir)
				continue
			}
			return nil
		}
		if len(entries) > 0 {
			return nil
		}
		if dir == stopParent {
			// We've reached the directory that holds the index — leave it
			// for ApplyAssets / removeManagedIndex to manage.
			return nil
		}
		if err := os.Remove(dir); err != nil {
			return nil
		}
		dir = filepath.Dir(dir)
	}
}
