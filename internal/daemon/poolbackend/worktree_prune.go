package poolbackend

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// WorktreePrune applies the core pool decision on the host with the workspace.
type WorktreePrune struct {
	Store     *poolstore.Store
	Clearance poolstore.WorktreeClearance
	Remove    func(context.Context, string, executor.WorktreeRecord) error
	Finalize  func(context.Context, string, executor.WorktreeRecord) error
}

type PruneSummary struct {
	Scanned, Deleted int
	Retained         []struct{ WorkspaceID, Reason string }
}

func (p WorktreePrune) Run(ctx context.Context, root string, layout runtimepath.Layout, now time.Time) (PruneSummary, error) {
	var summary PruneSummary
	if root == "" {
		return summary, errors.New("worktree prune requires a registered source root")
	}
	if p.Store == nil || p.Clearance == nil {
		return summary, errors.New("worktree prune requires a pool store and clearance check")
	}
	source, err := executor.CanonicalWorktreePath(root)
	if err != nil {
		return summary, err
	}
	common, err := executor.WorktreeCommonDirectory(ctx, source)
	if err != nil {
		return summary, err
	}
	runtimeRoot, err := executor.CanonicalWorktreePath(layout.Root)
	if err != nil {
		return summary, err
	}
	// Canonicalization would turn a relative input into an absolute path.
	if !filepath.IsAbs(layout.Root) {
		return summary, errors.New("worktree prune runtime directory must be outside repository")
	}
	if err := executor.ValidateManagedWorktreeLocation(filepath.FromSlash(source), common, filepath.FromSlash(runtimeRoot)); err != nil {
		return summary, fmt.Errorf("worktree prune runtime directory must be outside repository: %w", err)
	}
	layout.Root = filepath.FromSlash(runtimeRoot)
	if err := runtimepath.ValidateLayout(layout); err != nil {
		return summary, err
	}
	if p.Remove == nil {
		p.Remove = func(ctx context.Context, base string, record executor.WorktreeRecord) error {
			return executor.RemoveManagedWorktreeTree(ctx, base, record)
		}
	}
	if p.Finalize == nil {
		p.Finalize = executor.FinalizeManagedWorktree
	}

	base := layout.Workspaces()
	entries, runErr := executor.DiscoverManagedWorktrees(ctx, base, source)
	summary.Scanned = len(entries)
	for _, entry := range entries {
		reason := "invalid-record"
		var pruneErr error
		switch {
		case ctx.Err() != nil:
			reason, pruneErr = "deferred to next pass", ctx.Err()
		case entry.Err != nil:
			reason, pruneErr = "active-unknown", entry.Err
		case entry.Record != nil:
			record := *entry.Record
			result, err := p.Store.PruneWorktree(ctx, poolstore.PruneRequest{
				Record: record, Root: source, Now: now, Clearance: p.Clearance,
				Restore: func(ctx context.Context, d poolstore.PreEntryDecision) (bool, error) {
					return p.restorePreEntry(ctx, base, record, d)
				},
				Remove: func(ctx context.Context) error { return p.Remove(ctx, base, record) },
			})
			reason, pruneErr = result.Reason, err
			if result.Removed {
				if err := p.Finalize(ctx, base, record); err != nil {
					reason, pruneErr = "metadata-finalization-failed", worktreeFinalizationError{err}
				} else {
					summary.Deleted++
					continue
				}
			}
		}
		summary.Retained = append(summary.Retained, struct{ WorkspaceID, Reason string }{entry.SlotID, reason})
		if pruneErr != nil {
			runErr = errors.Join(runErr, pruneErr)
		}
	}
	return summary, runErr
}

type worktreeFinalizationError struct{ cause error }

func (e worktreeFinalizationError) Error() string { return "worktree metadata finalization failed" }
func (e worktreeFinalizationError) Unwrap() error { return e.cause }

func (p WorktreePrune) restorePreEntry(ctx context.Context, base string, record executor.WorktreeRecord, d poolstore.PreEntryDecision) (bool, error) {
	ref, known := record.LeaseReference()
	if !known || d.ProjectRoot != record.SourceRoot || d.WorktreePath != record.RootDir {
		return false, nil
	}
	slot, _ := executor.LockManagedPreEntryRecovery(ctx, base, d.ProjectRoot, d.WorktreePath,
		executor.ManagedEffectRecoveryKey{Lease: ref, RunID: record.RunID, TaskID: record.TaskID, Attempt: d.Attempt})
	if slot == nil {
		return false, ctx.Err()
	}
	defer slot.Close()
	// The slot rechecks the persisted identity and the closed entry marker
	// while holding the record writer lock.
	if err := slot.RecordVerifiedPreEntry(); err != nil {
		return false, err
	}
	return true, nil
}
