package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// This is the inverse of delayed-before-writer fencing. The barrier is inside
// the admitted production transaction, after its writes and before commit.
func TestDispatchLifecycleWriterAdmittedBeforeRefence(t *testing.T) {
	for _, kind := range []string{"reopen", "restore", "abandon", "seal_rejected", "acceptance"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			s, p, apply, stale := dispatchWriterFixture(t, ctx, kind)
			other, err := New(s.dbPath, s.projectRoot, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Close() }()
			admitted, resume := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-resume:
				default:
					close(resume)
				}
			})
			type applied struct {
				receipt daemonproto.DispatchLifecycleReceipt
				err     error
			}
			oldResult := make(chan applied, 1)
			go func() {
				var receipt daemonproto.DispatchLifecycleReceipt
				e := s.WithTx(ctx, func(tx storage.Store) error {
					var e error
					receipt, e = apply(tx)
					if e != nil {
						return e
					}
					close(admitted)
					select {
					case <-resume:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				oldResult <- applied{receipt, e}
			}()
			select {
			case <-admitted:
			case failed := <-oldResult:
				t.Fatalf("old writer failed before admission: %v", failed.err)
			case <-ctx.Done():
				t.Fatal("writer admission timed out")
			}
			entered := make(chan struct{})
			nextResult := make(chan error, 1)
			nextHandle := make(chan daemonproto.DispatchLifecycleHandle, 1)
			go func() {
				next := p
				next.Generation = "2"
				next.ClaimID = "new-writer"
				close(entered)
				r, e := other.OpenDispatchLifecycle(ctx, next)
				nextHandle <- r.Handle
				nextResult <- e
			}()
			<-entered
			close(resume)
			first := <-oldResult
			if first.err != nil {
				t.Fatal(first.err)
			}
			if err = <-nextResult; err != nil {
				t.Fatal(err)
			}
			snapshot, err := other.ReadDispatchLifecycle(ctx, lifecycleRead(p, <-nextHandle))
			if err != nil {
				t.Fatal(err)
			}
			before, err := json.Marshal(first.receipt)
			if err != nil {
				t.Fatal(err)
			}
			matched := 0
			for _, receipt := range snapshot.Receipts {
				if receipt.EffectID != first.receipt.EffectID {
					continue
				}
				matched++
				after, e := json.Marshal(receipt)
				if e != nil {
					t.Fatal(e)
				}
				if string(before) != string(after) || receipt.AppliedGeneration != "1" {
					t.Fatal("new epoch rewrote admitted receipt")
				}
			}
			if matched != 1 {
				t.Fatal("refence lost admitted writer receipt")
			}
			err = stale(other)
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
				t.Fatal("old writer retained authority after refence")
			}
		})
	}
}

func dispatchWriterFixture(t *testing.T, ctx context.Context, kind string) (*SQLiteStore, daemonproto.DispatchLifecycleOpenParams, func(storage.Store) (daemonproto.DispatchLifecycleReceipt, error), func(*SQLiteStore) error) {
	t.Helper()
	if kind == "acceptance" {
		s, p, _, raw, payload := acceptanceFixture(t)
		params, err := hostproto.DecodeGuardedEnqueueParams(raw)
		if err != nil {
			t.Fatal(err)
		}
		task, err := prepareDispatchAdmission(params, payload)
		if err != nil {
			t.Fatal(err)
		}
		return s, p, func(tx storage.Store) (daemonproto.DispatchLifecycleReceipt, error) {
			r, e := tx.(*txStore).acceptDispatch(ctx, params, task)
			if e != nil {
				return daemonproto.DispatchLifecycleReceipt{}, e
			}
			return *r.LifecycleReceipt, nil
		}, func(other *SQLiteStore) error { _, e := other.AcceptDispatch(ctx, raw, payload); return e }
	}
	s, p := lifecycleFixture(t)
	task, err := s.GetTask(ctx, p.Binding.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateTaskLifecycle(ctx, task.ID, sessionPatch(task, model.TaskStatusEscalated)); err != nil {
		t.Fatal(err)
	}
	p.Binding.EscalationID = "escalation"
	opened, err := s.OpenDispatchLifecycle(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	mutate := func(tx storage.Store) error {
		current, e := tx.GetTask(ctx, task.ID)
		if e != nil {
			return e
		}
		status, claimant := model.TaskStatusInProgress, hostproto.RedispatchClaimant
		if kind == "restore" && current.Status == model.TaskStatusInProgress {
			status = model.TaskStatusEscalated
			claimant = ""
		}
		patch := sessionPatch(current, status)
		patch.claimedBy = &claimant
		_, e = tx.(storage.TaskLifecycleStore).UpdateTaskLifecycle(ctx, task.ID, patch)
		return e
	}
	if kind == "restore" {
		if _, err = s.ApplyDispatchLifecycle(ctx, lifecycleApply(t, p, opened.Handle, "reopen"), mutate); err != nil {
			t.Fatal(err)
		}
	}
	if kind == "restore" || kind == "abandon" {
		if _, err = s.ApplyDispatchLifecycle(ctx, lifecycleApply(t, p, opened.Handle, "seal_rejected"), nil); err != nil {
			t.Fatal(err)
		}
	}
	params := lifecycleApply(t, p, opened.Handle, kind)
	return s, p, func(tx storage.Store) (daemonproto.DispatchLifecycleReceipt, error) {
		r, e := tx.(*txStore).applyDispatchLifecycle(ctx, params, mutate)
		return r.Receipt, e
	}, func(other *SQLiteStore) error { _, e := other.ApplyDispatchLifecycle(ctx, params, mutate); return e }
}
