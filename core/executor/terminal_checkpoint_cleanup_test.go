package executor

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

type terminalCleanupStore struct {
	*mockCheckpointStore
	beforeDelete func(context.Context)
}

func (s *terminalCleanupStore) DeleteCheckpoint(ctx context.Context, id string) error {
	if s.beforeDelete != nil {
		s.beforeDelete(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.mockCheckpointStore.DeleteCheckpoint(ctx, id)
}

func TestRuntimeTerminalCheckpointCleanupAfterCancellation(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, outcome := range []string{"complete", "handled-fail"} {
		t.Run(outcome, func(t *testing.T) {
			lease := newTestLease()
			p := &dispositionProvisioner{root: t.TempDir()}
			source := &optionRecordingTaskSource{}
			var engine RuntimeEngine = &stubEngine{output: gate.StageOutput{Data: "output"}}
			if outcome == "handled-fail" {
				lease.Contract.ExecutionTimeout = time.Millisecond
				engine = &blockingEngine{}
			}
			rt := NewRunnerRuntime(lease, p, engine, &stubGateRunner{}, source)
			ctx, cancel := context.WithCancel(WithLeaseBinding(context.Background(), LeaseBinding{TaskID: lease.TaskID, ExecutionID: "cleanup-run"}))
			defer cancel()
			store := &terminalCleanupStore{mockCheckpointStore: newMockCheckpointStore()}
			_ = store.SaveCheckpoint(ctx, GateCheckpoint{TaskID: lease.TaskID})
			store.beforeDelete = func(deleteCtx context.Context) {
				if !rt.workspaceRecovery.terminalConfirmed || (!source.completed && !source.failed) {
					t.Error("delete preceded confirmed terminal")
				}
				cancel()
				<-ctx.Done()
				if binding, ok := LeaseBindingFromContext(deleteCtx); !ok || binding.ExecutionID != "cleanup-run" {
					t.Error("cleanup lost execution binding")
				}
				deadline, ok := deleteCtx.Deadline()
				if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
					t.Error("checkpoint cleanup lacks bounded live deadline")
				}
			}
			rt.SetCheckpointStore(store)
			err := rt.Run(ctx)
			if outcome == "complete" && err != nil || outcome == "handled-fail" && !errors.Is(err, ErrExecutionTimeout) {
				t.Errorf("Run: %v", err)
			}
			if store.get(lease.TaskID) != nil {
				t.Error("confirmed terminal cancellation retained checkpoint")
			}
			if !slices.Contains(p.dispositions, WorktreeCleanupReady) {
				t.Errorf("cleanup-ready evidence missing: %v", p.dispositions)
			}
			if _, err := os.Stat(p.root); !os.IsNotExist(err) {
				t.Errorf("confirmed terminal cancellation retained workspace: %v", err)
			}
		})
	}
}

func TestRuntimeTerminalCheckpointCleanupLossAndFailure(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, arm := range []string{"healthy", "guard-loss", "cause-only-loss", "delete-failure", "budget-expiry"} {
		t.Run(arm, func(t *testing.T) {
			p := &dispositionProvisioner{root: t.TempDir()}
			rt := NewRunnerRuntime(newTestLease(), p, &stubEngine{}, &stubGateRunner{}, &optionRecordingTaskSource{})
			rt.workspace = &Workspace{RootDir: p.root}
			store := &terminalCleanupStore{mockCheckpointStore: newMockCheckpointStore()}
			_ = store.SaveCheckpoint(context.Background(), GateCheckpoint{TaskID: rt.lease.TaskID})
			rt.SetCheckpointStore(store)
			ctx := context.Background()
			lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
			switch arm {
			case "guard-loss":
				ctx = WithLeaseLossGuard(ctx, capturedLossGuard{lost})
			case "cause-only-loss":
				var cancel context.CancelCauseFunc
				ctx, cancel = context.WithCancelCause(WithLeaseLossGuard(ctx, capturedLossGuard{}))
				cancel(lost)
			case "delete-failure":
				store.deleteErr = errors.New("delete refused")
			case "budget-expiry":
				store.deleteErr = context.DeadlineExceeded
				store.beforeDelete = func(ctx context.Context) {
					if _, ok := ctx.Deadline(); !ok {
						t.Error("checkpoint cleanup budget missing")
						return
					}
					<-ctx.Done()
				}
			}
			rt.ensureFinalizer(ctx)
			_ = rt.finalizer.Finalize(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}})
			if arm == "healthy" {
				if store.get(rt.lease.TaskID) != nil {
					t.Error("healthy cleanup retained checkpoint")
				}
				if _, err := os.Stat(p.root); !os.IsNotExist(err) {
					t.Error("healthy cleanup retained workspace")
				}
			} else {
				if store.get(rt.lease.TaskID) == nil {
					t.Error("loss or delete failure removed checkpoint")
				}
				if _, err := os.Stat(p.root); err != nil {
					t.Error("loss or delete failure removed workspace")
				}
				if (arm == "guard-loss" || arm == "cause-only-loss") && store.deleteCount != 0 {
					t.Error("lease loss entered checkpoint delete")
				}
			}
		})
	}
}
