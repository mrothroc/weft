package executor

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"wefthq.dev/weft/core/gate"
)

type pendingCheckpointStore struct {
	*mockCheckpointStore
	beforeSave func(context.Context, GateCheckpoint)
}

func (s *pendingCheckpointStore) SaveCheckpoint(ctx context.Context, cp GateCheckpoint) error {
	s.beforeSave(ctx, cp)
	return s.mockCheckpointStore.SaveCheckpoint(ctx, cp)
}

// Start from previously clear evidence to test the save invariant independently
// of Run's conservative initialization when a checkpoint store is configured.
func TestRuntimeCheckpointSavesMarkRecoveryPending(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, site := range []string{"ordinary", "retry"} {
		t.Run(site, func(t *testing.T) {
			for _, failSave := range []bool{false, true} {
				name := "saved"
				if failSave {
					name = "save-error"
				}
				t.Run(name, func(t *testing.T) {
					p := &dispositionProvisioner{root: t.TempDir()}
					rt := NewRunnerRuntime(newTestLease(), p, &stubEngine{}, &stubGateRunner{}, &stubTaskSource{})
					rt.workspace = &Workspace{RootDir: p.root}
					rt.workspaceRecovery = NewWorkspaceRecoveryState(false)
					rt.workspaceRecovery.TerminalConfirmed()
					ctx := context.Background()
					store := &pendingCheckpointStore{mockCheckpointStore: newMockCheckpointStore()}
					store.beforeSave = func(saveCtx context.Context, cp GateCheckpoint) {
						if rt.workspaceRecovery.checkpointCleared {
							t.Error("checkpoint still clear at store entry")
						}
						if saveCtx != ctx || cp.TaskID != rt.lease.TaskID {
							t.Error("save lost context or checkpoint identity")
						}
					}
					if failSave {
						store.saveErr = errors.New("save unavailable")
					}
					rt.SetCheckpointStore(store)
					if site == "retry" {
						rt.saveGateRetryCheckpoint(ctx, gate.StageOutput{Data: "evidence"}, 1)
					} else {
						rt.saveCheckpoint(ctx, gate.StageOutput{Data: "evidence"})
					}
					if store.saveCount != 1 {
						t.Fatalf("save count = %d, want 1", store.saveCount)
					}
					if !failSave && store.get(rt.lease.TaskID) == nil {
						t.Fatal("checkpoint missing")
					}
					allowed, err := rt.workspaceRecovery.PrepareCleanup(ctx, p, rt.workspace)
					if err != nil || allowed || rt.workspaceRecovery.checkpointCleared || slices.Contains(p.dispositions, WorktreeCleanupReady) {
						t.Errorf("checkpoint save permitted cleanup: allowed=%v err=%v cleared=%v dispositions=%v", allowed, err, rt.workspaceRecovery.checkpointCleared, p.dispositions)
					}
				})
			}
		})
	}
}

func TestSaveWorkspaceCheckpointMeteredPendingBeforeSave(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, arm := range []string{"saved", "save-error", "nil-recovery"} {
		t.Run(arm, func(t *testing.T) {
			recovery := NewWorkspaceRecoveryState(false)
			if arm == "nil-recovery" {
				recovery = nil
			}
			type markerKey struct{}
			ctx := context.WithValue(context.Background(), markerKey{}, "original")
			cp := GateCheckpoint{CommandID: "shared-command", TaskID: "shared-save", RetryCount: 3, GateNames: []string{"verification"}}
			store := &pendingCheckpointStore{mockCheckpointStore: newMockCheckpointStore()}
			store.beforeSave = func(saveCtx context.Context, saved GateCheckpoint) {
				if recovery != nil && recovery.checkpointCleared {
					t.Error("recovery not pending before store entry")
				}
				if saveCtx != ctx || !reflect.DeepEqual(saved, cp) {
					t.Error("helper changed original context or checkpoint")
				}
			}
			if arm == "save-error" {
				store.saveErr = errors.New("save unavailable")
			}
			before := GlobalCheckpointMetrics.SaveTotal.Load()
			saved := SaveWorkspaceCheckpointMetered(ctx, store, cp, recovery)
			wantSaved := arm != "save-error"
			if saved != wantSaved || store.saveCount != 1 {
				t.Errorf("saved=%v calls=%d, want saved=%v calls=1", saved, store.saveCount, wantSaved)
			}
			wantDelta := int64(0)
			if wantSaved {
				wantDelta = 1
			}
			if delta := GlobalCheckpointMetrics.SaveTotal.Load() - before; delta != wantDelta {
				t.Errorf("SaveTotal delta=%d, want %d", delta, wantDelta)
			}
			if recovery != nil && recovery.checkpointCleared {
				t.Error("save failure or success left recovery clear")
			}
			if wantSaved && !reflect.DeepEqual(store.get(cp.TaskID), &cp) {
				t.Error("saved checkpoint changed")
			}
		})
	}
}
