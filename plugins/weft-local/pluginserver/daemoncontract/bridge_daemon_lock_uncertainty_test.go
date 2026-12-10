//go:build unix

package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

type lostLockAcknowledgment struct {
	*composedBridge
	acks, unlocks atomic.Int32
}

func (b *lostLockAcknowledgment) LockTask(ctx context.Context, id, owner string) error {
	if err := b.call(ctx, daemonproto.MethodDaemonLock, daemonproto.LockParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil); err != nil {
		return err
	}
	return errors.New("committed lock acknowledgment lost")
}
func (b *lostLockAcknowledgment) UnlockTask(context.Context, string, string) error {
	b.unlocks.Add(1)
	return nil
}
func (b *lostLockAcknowledgment) AckTask(ctx context.Context, token string) error {
	b.acks.Add(1)
	return b.composedBridge.AckTask(ctx, token)
}

func TestCompletionLockLostAcknowledgmentRefusesWithoutBlindUndo(t *testing.T) {
	t.Parallel()
	for _, scoped := range []bool{false, true} {
		name := "unscoped-row"
		if scoped {
			name = "scoped-row"
		}
		t.Run(name, func(t *testing.T) { testCompletionLockLostAcknowledgmentRefusesWithoutBlindUndo(t, scoped) })
	}
}

func testCompletionLockLostAcknowledgmentRefusesWithoutBlindUndo(t *testing.T, scoped bool) {
	h := servertest.NewWorkerHarness(t)
	taskID := h.SeedTask(json.RawMessage(`{}`), executor.TaskContract{}, "engine", nil)
	rowRoot := ""
	if scoped {
		rowRoot = h.Root
		if _, err := h.Store.DB().Exec(`UPDATE task_queue SET project_root=? WHERE task_id=?`, h.Root, taskID); err != nil {
			t.Fatal(err)
		}
	}
	var storedRoot string
	if err := h.Store.DB().QueryRow(`SELECT project_root FROM task_queue WHERE task_id=?`, taskID).Scan(&storedRoot); err != nil || storedRoot != rowRoot {
		t.Fatalf("uncertain lock stored root=%q, want %q: %v", storedRoot, rowRoot, err)
	}
	b := &lostLockAcknowledgment{composedBridge: &composedBridge{h: h, polled: make(chan struct{})}}
	var engines atomic.Int32
	loop := coreworker.NewWorkerLoop(b, b, b, func(string) (executor.RuntimeEngine, error) {
		engines.Add(1)
		return nil, errors.New("uncertain admission must not execute")
	}, progressTestWorkspace{h.Root}, nil, coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: servertest.WorkerID, Labels: map[string]string{coreworker.ProjectRootLabel: h.Root}}, 1, time.Millisecond, time.Millisecond)
	loop.SetTaskLocker(b)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	losses := make(chan executor.LeaseLoss, 1)
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, _ string) {
		select {
		case losses <- loss:
		default:
		}
		cancel()
	})
	if err := loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case loss := <-losses:
		if loss.TaskID != taskID || loss.Reason != executor.LeaseLossCancelled {
			t.Fatal("uncertain lock produced wrong loss")
		}
	default:
		t.Fatal("lost lock acknowledgment did not refuse admission")
	}
	if engines.Load() != 0 || b.acks.Load() != 0 || b.unlocks.Load() != 0 {
		t.Fatal("uncertain lock admitted work or blindly undid lock")
	}
	task, err := h.Store.GetTask(t.Context(), taskID)
	if err != nil || task.ClaimedBy != servertest.WorkerID || task.LockedBy != servertest.WorkerID || task.Status != model.TaskStatusClaimed {
		t.Fatal("uncertain committed admission claimed rollback or applied fallback task state")
	}
}
