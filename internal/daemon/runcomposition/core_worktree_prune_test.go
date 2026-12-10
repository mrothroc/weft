package runcomposition

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

type corePruneClearance struct{}

func (corePruneClearance) Begin(context.Context, executor.WorktreeRecord) (poolstore.WorktreeClearanceHold, string, error) {
	return corePruneHold{}, "", nil
}

type corePruneHold struct{}

func (corePruneHold) Remaining() time.Duration  { return time.Hour }
func (corePruneHold) End(context.Context) error { return nil }

func TestNewCoreWorktreePrune(t *testing.T) {
	store := new(poolstore.Store)
	clearance := corePruneClearance{}
	p, err := NewCoreWorktreePrune(store, clearance)
	if err != nil || p.Store != store || p.Clearance != clearance || p.Remove == nil || p.Finalize == nil {
		t.Fatalf("incomplete prune composition: %v", err)
	}
	if _, err := NewCoreWorktreePrune(nil, clearance); err == nil {
		t.Error("constructor accepted a nil store")
	}
	if _, err := NewCoreWorktreePrune(store, nil); err == nil {
		t.Error("constructor accepted nil clearance")
	}
}
