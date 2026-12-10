package poolstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/sqliteguard"
)

type pruneHold struct {
	remaining time.Duration
	ends      int
	endErr    error
	onEnd     func()
}

func (h *pruneHold) Remaining() time.Duration { return h.remaining }
func (h *pruneHold) End(context.Context) error {
	h.ends++
	if h.onEnd != nil {
		h.onEnd()
	}
	return h.endErr
}

type pruneClearanceFunc func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error)

func (f pruneClearanceFunc) Begin(ctx context.Context, record executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
	return f(ctx, record)
}

// clearPrune is the common clear result whose hold outlives the remove bound.
func clearPrune(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
	return &pruneHold{remaining: time.Hour}, "", nil
}

func pruneStoreRecord(t *testing.T, s *Store, offer Offer) executor.WorktreeRecord {
	t.Helper()
	ref := offer.ExecutionRef(s.root).Binding.Lease
	return executor.WorktreeRecord{
		Version: executor.WorktreeRecordVersion, WorkspaceID: "workspace", RootDir: filepath.Join(t.TempDir(), "tree"),
		RunID: offer.Run.RunID, TaskID: offer.Run.TaskRef, SourceRoot: s.root, State: "ready",
		LeaseToken: ref.Token, LeaseGeneration: ref.Generation, RecoveryDisposition: executor.WorktreeCleanupReady,
		LastRenewalServerTime: testTime, HeartbeatInterval: time.Second,
		ExternalEffect: &executor.ExternalEffectRecord{Scope: executor.ExternalEffectScope, Status: "unstarted"},
	}
}

func completePruneRun(t *testing.T, s *Store, ref ExecutionRef, kind TerminalKind) {
	t.Helper()
	ackPruneOffer(t, s, ref)
	if _, err := s.SettleTerminal(t.Context(), TerminalRequest{
		ExecutionRef: ref, OperationKey: "terminal", Kind: kind,
		Drain: &executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPruneWorktreePolicy(t *testing.T) {
	for _, tt := range []struct {
		name, reason string
	}{
		{"empty-root", "empty-root"}, {"invalid-callback", "invalid-callback"},
		{"external-effect-hold", "external-effect-hold"}, {"legacy-record", "legacy-record"},
		{"invalid-generation", "invalid-generation"}, {"source-conflict", "source-conflict"},
		{"changed-token", "queue-scope-conflict"}, {"changed-run", "queue-scope-conflict"}, {"changed-run-live", "queue-scope-conflict"},
		{"grant-token", "queue-scope-conflict"}, {"held-grant-token", "queue-scope-conflict"}, {"wrong-generation", "queue-scope-conflict"}, {"process-hold", "process-drain-hold"},
		{"stale-activity", "active-unknown"}, {"live-lease", "live-lease"},
		{"invalid-activity", "invalid-activity"}, {"unsettled-operation", "external-effect-hold"},
		{"pending", "not-expired-and-idle"}, {"idle", ""}, {"absent", ""},
		{"unpublished-new-generation", ""}, {"ambiguous-allocation", "ambiguous-allocation"},
		{"inspection-only", "not-expired-and-idle"}, {"recovery-unsettled", "recovery-unsettled"},
		{"clearance", "recovery-reference"}, {"completed", ""}, {"failed", ""}, {"cancelled", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := testTime
			s := openPool(t, projectRoot(t), func() time.Time { return now })
			offer := enqueuePruneOffer(t, s, "prune")
			record := pruneStoreRecord(t, s, offer)
			ref := offer.ExecutionRef(s.root)
			switch tt.name {
			case "live-lease", "changed-run-live", "idle", "unpublished-new-generation":
			case "pending", "held-grant-token":
				abortPruneOffer(t, s, ref)
			case "unsettled-operation":
				beginPruneOperation(t, s, ref)
				now = now.Add(time.Second)
			case "process-hold":
				ackPruneOffer(t, s, ref)
				settleUnknown(t, s, ref)
			case "failed":
				completePruneRun(t, s, ref, TerminalFail)
			case "cancelled":
				completePruneRun(t, s, ref, TerminalSchedulerCancel)
			default:
				completePruneRun(t, s, ref, TerminalComplete)
			}
			removed := false
			req := PruneRequest{Record: record, Root: s.root, Now: now,
				Clearance: pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
					if tt.name == "clearance" {
						return nil, "recovery-reference", nil
					}
					return &pruneHold{remaining: time.Hour}, "", nil
				}),
				Remove: func(context.Context) error { removed = true; return nil },
			}
			switch tt.name {
			case "empty-root":
				req.Root = ""
			case "invalid-callback":
				req.Clearance = nil
			case "external-effect-hold":
				req.Record.RecoveryCause = "evidence_unavailable"
			case "legacy-record":
				req.Record.LeaseToken = ""
			case "invalid-generation":
				req.Record.LeaseGeneration = "0"
			case "source-conflict":
				req.Record.SourceRoot = projectRoot(t)
			case "changed-token":
				req.Record.LeaseToken += "-changed"
			case "changed-run":
				req.Record.RunID = "unrecognized-run"
			case "changed-run-live":
				other := enqueueRouted(t, s, "other-run", "local", "engine", 1)
				next := acquirePruneOffer(t, s, "next", "offer")
				if next.Run.RunID != other.RunID {
					t.Fatal("expected the other run to be offered")
				}
				req.Record.RunID = other.RunID
			case "grant-token":
				req.Record.LeaseToken = offer.Grant.LeaseToken
			case "held-grant-token":
				req.Record.LeaseToken = offer.Grant.LeaseToken
				req.Record.EntryClosed, req.Record.RecoveryDisposition = true, executor.WorktreeInspectionOnly
				req.Restore = func(context.Context, PreEntryDecision) (bool, error) {
					t.Fatal("restore called with the private grant credential")
					return false, nil
				}
			case "wrong-generation":
				req.Record.LeaseGeneration = "2"
			case "stale-activity":
				if err := os.WriteFile(filepath.Join(filepath.Dir(record.RootDir), "activity-stale.json"), []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "invalid-activity":
				req.Record.LastRenewalServerTime = now.Add(time.Second)
			case "idle":
				req.Now = now.Add(3 * time.Second)
			case "absent":
				req.Record.RunID = "absent-run"
				req.Record.LeaseToken = "absent-token"
			case "unpublished-new-generation":
				now = now.Add(time.Second)
				acquirePruneOffer(t, s, "next", "offer")
				now = now.Add(time.Second)
				req.Now = now
				req.Record.State = "allocating"
				req.Record.RecoveryDisposition = executor.WorktreeUnpublished
			case "ambiguous-allocation", "recovery-unsettled", "inspection-only":
				req.Record.RecoveryDisposition = executor.WorktreeRecoveryUnsettled
				if tt.name == "inspection-only" {
					req.Record.RecoveryDisposition = executor.WorktreeInspectionOnly
				} else {
					req.Now = now.Add(3 * time.Second)
					if tt.name == "ambiguous-allocation" {
						req.Record.State = "allocating"
					}
				}
			}
			got, err := s.PruneWorktree(t.Context(), req)
			wantRemoved := tt.reason == ""
			wantErr := tt.name == "empty-root" || tt.name == "invalid-callback"
			if (err != nil) != wantErr || got.Reason != tt.reason || got.Removed != wantRemoved || removed != wantRemoved {
				t.Fatalf("prune = %+v, error = %v, Remove called = %v; want reason %q, removed %v, error %v",
					got, err, removed, tt.reason, wantRemoved, wantErr)
			}
		})
	}
}

func pruneDeadlineStore(t *testing.T) (*Store, executor.WorktreeRecord) {
	t.Helper()
	s := openPool(t, projectRoot(t), func() time.Time { return testTime })
	offer := enqueuePruneOffer(t, s, "prune-deadline")
	completePruneRun(t, s, offer.ExecutionRef(s.root), TerminalComplete)
	return s, pruneStoreRecord(t, s, offer)
}

func TestPruneWorktreeClearanceDeadlineRefusesRemove(t *testing.T) {
	s, record := pruneDeadlineStore(t)
	hold := &pruneHold{remaining: pruneRemoveBound + pruneClearanceMargin - time.Nanosecond}
	removed := false
	got, err := s.PruneWorktree(t.Context(), PruneRequest{Record: record, Root: s.root, Now: testTime,
		Clearance: pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
			return hold, "", nil
		}),
		Remove: func(context.Context) error { removed = true; return nil },
	})
	if err != nil || got.Reason != "clearance-deadline" || got.Removed || removed || hold.ends != 1 {
		t.Fatalf("deadline prune = %+v, %v, Remove called = %v, End calls = %d", got, err, removed, hold.ends)
	}
}

func TestPruneWorktreeClearanceExactBoundaryRemoves(t *testing.T) {
	s, record := pruneDeadlineStore(t)
	hold := &pruneHold{remaining: pruneRemoveBound + pruneClearanceMargin}
	removed := false
	got, err := s.PruneWorktree(t.Context(), PruneRequest{Record: record, Root: s.root, Now: testTime,
		Clearance: pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
			return hold, "", nil
		}),
		Remove: func(context.Context) error { removed = true; return nil },
	})
	if err != nil || !got.Removed || got.Reason != "" || !removed || hold.ends != 1 {
		t.Fatalf("boundary prune = %+v, %v, Remove called = %v, End calls = %d", got, err, removed, hold.ends)
	}
}

// A Remove callback must see a deadline wider than the ordinary writer bound,
// otherwise the caller's writerTimeout (5s) silently truncates pruneRemoveBound.
func TestPruneWorktreeRemoveDeadlineExceedsWriterTimeout(t *testing.T) {
	s, record := pruneDeadlineStore(t)
	hold := &pruneHold{remaining: time.Hour}
	var remaining time.Duration
	got, err := s.PruneWorktree(t.Context(), PruneRequest{Record: record, Root: s.root, Now: testTime,
		Clearance: pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
			return hold, "", nil
		}),
		Remove: func(rctx context.Context) error {
			deadline, ok := rctx.Deadline()
			if !ok {
				t.Fatal("Remove context has no deadline")
			}
			remaining = time.Until(deadline)
			return nil
		},
	})
	if err != nil || !got.Removed || got.Reason != "" || hold.ends != 1 {
		t.Fatalf("remove-deadline prune = %+v, %v, End calls = %d", got, err, hold.ends)
	}
	if remaining <= writerTimeout || remaining > pruneRemoveBound {
		t.Fatalf("Remove deadline remaining = %s, want > %s and <= %s", remaining, writerTimeout, pruneRemoveBound)
	}
}

// pruneNativeBusy returns a real SQLITE_BUSY from the driver so a whole-attempt
// immediate retry can be exercised without a live second writer.
func pruneNativeBusy(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	holder.SetMaxOpenConns(1)
	if _, err := holder.Exec("CREATE TABLE x (v INTEGER)"); err != nil {
		t.Fatal(err)
	}
	conn, err := holder.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") })
	waiter, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = waiter.Close() })
	_, busy := waiter.Exec("BEGIN IMMEDIATE")
	if !sqliteguard.IsContention(busy) {
		t.Fatalf("fixture did not produce native contention: %v", busy)
	}
	return busy
}

func TestPruneWorktreeClearanceRetriesBeginOnce(t *testing.T) {
	s, record := pruneDeadlineStore(t)
	busy := pruneNativeBusy(t)
	var events []string
	next := 0
	clearance := pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
		next++
		id := next
		events = append(events, fmt.Sprintf("begin-%d", id))
		return &pruneHold{remaining: time.Hour, onEnd: func() { events = append(events, fmt.Sprintf("end-%d", id)) }}, "", nil
	})
	pruneAttemptHook = func(attempt int, phase string) error {
		if phase == "begin" && attempt == 1 {
			return busy
		}
		return nil
	}
	t.Cleanup(func() { pruneAttemptHook = nil })
	removes := 0
	got, err := s.PruneWorktree(t.Context(), PruneRequest{Record: record, Root: s.root, Now: testTime,
		Clearance: clearance,
		Remove:    func(context.Context) error { removes++; return nil },
	})
	if err != nil || !got.Removed || got.Reason != "" || removes != 1 {
		t.Fatalf("retried-begin prune = %+v, %v, Remove calls = %d", got, err, removes)
	}
	want := []string{"begin-1", "end-1", "begin-2", "end-2"}
	if !slices.Equal(events, want) {
		t.Fatalf("hold events = %v, want %v", events, want)
	}
}

func TestPruneWorktreeClearanceRetriesAfterRemoveOnce(t *testing.T) {
	s, record := pruneDeadlineStore(t)
	busy := pruneNativeBusy(t)
	var events []string
	begins, ends := 0, 0
	clearance := pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
		begins++
		id := begins
		events = append(events, fmt.Sprintf("begin-%d", id))
		return &pruneHold{remaining: time.Hour, onEnd: func() { ends++; events = append(events, fmt.Sprintf("end-%d", id)) }}, "", nil
	})
	pruneAttemptHook = func(attempt int, phase string) error {
		if phase == "remove" && attempt == 1 {
			return busy
		}
		return nil
	}
	t.Cleanup(func() { pruneAttemptHook = nil })
	removes := 0
	got, err := s.PruneWorktree(t.Context(), PruneRequest{Record: record, Root: s.root, Now: testTime,
		Clearance: clearance,
		Remove:    func(context.Context) error { removes++; return nil },
	})
	if err == nil || got.Removed || got.Reason != "prune-error" {
		t.Fatalf("post-remove retry = %+v, %v; want not removed with an error", got, err)
	}
	if begins != 1 || removes != 1 || ends != 1 {
		t.Fatalf("begins=%d removes=%d ends=%d, want 1/1/1 (events %v)", begins, removes, ends, events)
	}
}

func TestPruneWorktreeClearanceEndsHoldOnRemoveError(t *testing.T) {
	s, record := pruneDeadlineStore(t)
	hold := &pruneHold{remaining: time.Hour}
	removeErr := errors.New("remove failed")
	got, err := s.PruneWorktree(t.Context(), PruneRequest{Record: record, Root: s.root, Now: testTime,
		Clearance: pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
			return hold, "", nil
		}),
		Remove: func(context.Context) error { return removeErr },
	})
	if !errors.Is(err, removeErr) || got.Removed || got.Reason != "prune-error" || hold.ends != 1 {
		t.Fatalf("remove-error prune = %+v, %v, End calls = %d", got, err, hold.ends)
	}
}

func TestPruneWorktreeClearanceEndsHoldWhenContextCancelled(t *testing.T) {
	s, record := pruneDeadlineStore(t)
	hold := &pruneHold{remaining: time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	got, err := s.PruneWorktree(ctx, PruneRequest{Record: record, Root: s.root, Now: testTime,
		Clearance: pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
			cancel()
			return hold, "", nil
		}),
		Remove: func(context.Context) error { return nil },
	})
	if hold.ends != 1 {
		t.Fatalf("cancelled prune End calls = %d, want 1 (result %+v, err %v)", hold.ends, got, err)
	}
}

func TestPruneWorktreeClearanceEndErrorKeepsRemoved(t *testing.T) {
	s, record := pruneDeadlineStore(t)
	endErr := errors.New("end failed")
	hold := &pruneHold{remaining: time.Hour, endErr: endErr}
	got, err := s.PruneWorktree(t.Context(), PruneRequest{Record: record, Root: s.root, Now: testTime,
		Clearance: pruneClearanceFunc(func(context.Context, executor.WorktreeRecord) (WorktreeClearanceHold, string, error) {
			return hold, "", nil
		}),
		Remove: func(context.Context) error { return nil },
	})
	if !got.Removed || got.Reason != "" || !errors.Is(err, endErr) || hold.ends != 1 {
		t.Fatalf("end-error prune = %+v, %v, End calls = %d; want Removed true and joined End error", got, err, hold.ends)
	}
}

func TestPruneWorktreeRacingGrant(t *testing.T) {
	root := projectRoot(t)
	now := testTime.Add(3 * time.Second)
	s := openPool(t, root, func() time.Time { return testTime })
	old := enqueuePruneOffer(t, s, "racing-grant")
	record := pruneStoreRecord(t, s, old)
	reg := testRegistration(root, "new", 1)
	registerPoolWorker(t, s, reg)
	writerEntered := make(chan struct{})
	pruneStarted := make(chan struct{})
	writer := openPool(t, root, func() time.Time {
		close(writerEntered)
		<-pruneStarted
		return now
	})
	removed := false
	req := PruneRequest{Record: record, Root: root, Now: now,
		Clearance: pruneClearanceFunc(clearPrune),
		Remove:    func(context.Context) error { removed = true; return nil },
	}
	type outcome struct {
		result PruneResult
		err    error
	}
	finished := make(chan outcome, 1)
	offered := make(chan error, 1)
	go func() {
		_, err := writer.AcquireNext(t.Context(), offerRequest(reg, "replacement"))
		offered <- err
	}()
	select {
	case <-writerEntered:
	case err := <-offered:
		t.Fatalf("replacement offer before writer reservation: %v", err)
	}
	go func() {
		close(pruneStarted)
		result, err := s.PruneWorktree(t.Context(), req)
		finished <- outcome{result, err}
	}()
	if err := <-offered; err != nil {
		t.Fatal(err)
	}
	got := <-finished
	if got.err != nil || got.result.Reason != "live-lease" || got.result.Removed || removed {
		t.Fatalf("prune after racing grant = %+v, %v, Remove called = %v", got.result, got.err, removed)
	}
}

func TestPruneWorktreeRemovalHoldsWriter(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, func() time.Time { return testTime })
	other := openPool(t, root, func() time.Time { return testTime })
	offer := enqueuePruneOffer(t, s, "remove-with-writer")
	completePruneRun(t, s, offer.ExecutionRef(root), TerminalComplete)
	calls := 0
	result, err := s.PruneWorktree(t.Context(), PruneRequest{
		Record: pruneStoreRecord(t, s, offer), Root: root, Now: testTime,
		Clearance: pruneClearanceFunc(clearPrune),
		Remove: func(ctx context.Context) error {
			calls++
			_, err := other.db.ExecContext(ctx, "BEGIN IMMEDIATE")
			if err == nil {
				_, _ = other.db.ExecContext(ctx, "ROLLBACK")
				return errors.New("another writer acquired the reservation during Remove")
			}
			return err
		},
	})
	if !sqliteguard.IsContention(err) || result.Removed || result.Reason != "prune-error" || calls != 1 {
		t.Fatalf("prune with callback contention = %+v, %v, Remove calls = %d, want one rolled-back attempt", result, err, calls)
	}
}

func TestPruneWorktreePreEntryInterruption(t *testing.T) {
	for _, stage := range []string{"restore-error", "restore-refused", "remove-error"} {
		t.Run(stage, func(t *testing.T) {
			s := openPool(t, projectRoot(t), func() time.Time { return testTime })
			offer := enqueuePruneOffer(t, s, "prune-pre-entry")
			abortPruneOffer(t, s, offer.ExecutionRef(s.root))
			record := pruneStoreRecord(t, s, offer)
			record.EntryClosed, record.RecoveryDisposition = true, executor.WorktreeInspectionOnly
			ref := offer.ExecutionRef(s.root).Binding.Lease
			calls := 0
			interrupted := errors.New("interrupted")
			req := PruneRequest{Record: record, Root: s.root, Now: testTime,
				Clearance: pruneClearanceFunc(clearPrune),
				Remove:    func(context.Context) error { calls++; return nil },
			}
			if stage == "remove-error" {
				if _, proven, err := s.PreEntryDecision(t.Context(), ref, record.RunID, s.root, record.RootDir); err != nil || !proven {
					t.Fatalf("seed decision = %v, %v", proven, err)
				}
				req.Record.OwnerVerifiedPreEntry = &ref
				req.Remove = func(context.Context) error { calls++; return interrupted }
			} else {
				req.Restore = func(context.Context, PreEntryDecision) (bool, error) {
					if stage == "restore-error" {
						return false, interrupted
					}
					return false, nil
				}
			}
			got, err := s.PruneWorktree(t.Context(), req)
			wantCalls, reason := 0, "external-effect-hold"
			if stage == "remove-error" {
				wantCalls, reason = 1, "prune-error"
			}
			if errors.Is(err, interrupted) != (stage != "restore-refused") || got.Removed || got.Reason != reason || calls != wantCalls {
				t.Fatalf("interrupted prune = %+v, %v, Remove calls = %d", got, err, calls)
			}
			d, pending, err := s.PendingPreEntryDecision(t.Context(), ref, record.RunID, record.RootDir)
			if err != nil || !pending {
				t.Fatalf("decision lost on interruption: pending = %v, error = %v", pending, err)
			}
			req.Remove = func(context.Context) error { calls++; return nil }
			if stage != "remove-error" {
				req.Restore = func(_ context.Context, replay PreEntryDecision) (bool, error) {
					if replay != d {
						t.Fatal("restore did not replay the interrupted decision")
					}
					return true, nil
				}
				got, err := s.PruneWorktree(t.Context(), req)
				if err != nil || got.Removed || got.Reason != "pre-entry-proof-restored" || calls != 0 {
					t.Fatalf("replayed restore = %+v, %v, Remove calls = %d", got, err, calls)
				}
				if _, pending, err := s.PendingPreEntryDecision(t.Context(), ref, record.RunID, record.RootDir); err != nil || pending {
					t.Fatalf("decision after restore: pending = %v, error = %v", pending, err)
				}
				req.Record.OwnerVerifiedPreEntry = &ref
			}
			got, err = s.PruneWorktree(t.Context(), req)
			if err != nil || !got.Removed || got.Reason != "" || calls != wantCalls+1 {
				t.Fatalf("retry after verified pre-entry = %+v, %v, Remove calls = %d", got, err, calls)
			}
			if _, pending, err := s.PendingPreEntryDecision(t.Context(), ref, record.RunID, record.RootDir); err != nil || pending {
				t.Fatalf("decision after successful retry: pending = %v, error = %v", pending, err)
			}
		})
	}
}
