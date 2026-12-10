package runcomposition

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/poolbackend"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

// NewCoreWorktreePrune composes the pool decision with checked workspace removal.
func NewCoreWorktreePrune(store *poolstore.Store, clearance poolstore.WorktreeClearance) (poolbackend.WorktreePrune, error) {
	if store == nil || clearance == nil {
		return poolbackend.WorktreePrune{}, errors.New("core worktree prune requires a pool store and clearance check")
	}
	return poolbackend.WorktreePrune{
		Store: store, Clearance: clearance,
		Remove: func(ctx context.Context, base string, record executor.WorktreeRecord) error {
			return executor.RemoveManagedWorktreeTree(ctx, base, record)
		},
		Finalize: executor.FinalizeManagedWorktree,
	}, nil
}
