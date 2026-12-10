package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/mcp"
)

func nativeUndecidedCase(t *testing.T) {
	testNativeEffectExpiryVariants(t, nativeUndecidedWithWorkspaceKind)
}

func nativeUndecidedWithWorkspaceKind(t *testing.T, nonManaged bool) {
	restoreLegacy := legacyProviderManifest(t)
	t.Cleanup(restoreLegacy)

	// AC 9 legacy control: only a pre-capability grant restores on expiry;
	// current declared crash grants remain held for explicit audited release.

	f := newNativeProducerFixture(t)
	if nonManaged {
		f.workspaceKind = "project_root"
	}
	id := f.task("blocked report expires")
	f.pass(1)
	slots, e := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
	if e != nil || len(slots) != 1 {
		t.Fatalf("admission missing %v %v", slots, e)
	}
	var unknown atomic.Bool
	b, lease, a := f.clockedLease(t, &unknown)
	entered, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	var complete, fail, decline atomic.Int32
	f.wire = func(ctx context.Context, m string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		switch m {
		case daemonproto.MethodWorkerComplete:
			if complete.Add(1) == 1 {
				unknown.Store(true)
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		case daemonproto.MethodWorkerFail:
			fail.Add(1)
		case daemonproto.MethodWorkerDecline:
			decline.Add(1)
		}
		return next(ctx, m, raw)
	}
	engine := nativeProducerEngine(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
		return gate.StageOutput{Data: "unconfirmed output"}, nil
	})
	_, done := f.runOnce(t, b, lease, a, engine, nil)
	nativeAwait(t, entered)
	if f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND status='leased' AND lease_generation=?", id, lease.LeaseGeneration) != 1 {
		t.Fatal("report committed before its barrier")
	}
	expireNativePredecessor(f, lease.LeaseToken, nonManaged)
	// Exactly one cold use-case invocation recovers the expired acquisition;
	// no second producer, external pass or release of the blocked report is used.
	cold := nativeProducerAtRoot(t, f.root)
	cold.reconcile()
	if cold.capacity() != 1 {
		t.Fatal("blocked reporter changed accepted capacity")
	}
	if nonManaged {
		if f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND status='pending' AND lease_generation>?", id, lease.Run.RunID, lease.LeaseGeneration) != 1 {
			t.Fatal("blocked reporter prevented FIRST-pass fenced expiry recovery")
		}
	} else {
		assertNativeExpiryHeld(t, f, *lease, slots[0].ProviderAdmissionKey)
	}
	finish()
	out := nativeAwait(t, done)
	var terminal *executor.TerminalReportError
	if !errors.As(out.err, &terminal) || terminal.Report != executor.TerminalReportComplete || out.observation.Terminal.Confirmed {
		t.Fatalf("late reply revived old terminal authority: %+v %v", out.observation, out.err)
	}
	if complete.Load() != 1 || fail.Load() != 0 || decline.Load() != 0 || a.late.Load() != 0 || a.inflight.Load() != 0 || a.declines.Load() != 0 {
		t.Fatalf("uncertainty revived authority/fallback: complete=%d fail=%d decline=%d renewal=%d in-flight=%d authority-decline=%d", complete.Load(), fail.Load(), decline.Load(), a.late.Load(), a.inflight.Load(), a.declines.Load())
	}
	if !nonManaged {
		assertNativeExpiryHeld(t, f, *lease, slots[0].ProviderAdmissionKey)
		assertNativeExpiryFenced(t, cold)
		return
	}
	if f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=? AND status='pending'", id, lease.Run.RunID, slots[0].ProviderAdmissionKey) != 1 {
		t.Fatal("late report changed the recovered same-key run")
	}
	// The same admitted run can be re-acquired and completed.
	cold.workspaceKind = f.workspaceKind
	b2, next, a2 := cold.clockedLease(t, nil)
	if next.Run.RunID != lease.Run.RunID || next.LeaseGeneration == lease.LeaseGeneration || next.ExecutionID == lease.ExecutionID {
		t.Fatal("expired generation was reactivated")
	}
	_, nextDone := cold.runOnce(t, b2, next, a2, engine, nil)
	nextOut := nativeAwait(t, nextDone)
	if nextOut.err != nil || !nextOut.observation.Terminal.Confirmed {
		t.Fatalf("recovered run did not complete: %+v %v", nextOut.observation, nextOut.err)
	}
	cold.reconcile()
	if cold.capacity() != 0 || cold.count("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND status='completed' AND run_attempt=2", id, lease.Run.RunID) != 1 {
		t.Fatal("recovery stranded capacity or duplicated admitted run")
	}
}
