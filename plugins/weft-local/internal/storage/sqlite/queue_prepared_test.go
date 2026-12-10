package sqlite

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type preparedRow struct {
	Status            string
	Owner, At, Expiry *string
	Generation        int64
	Attempt           uint64
	EffectState       string
}

func readPreparedRow(t *testing.T, s *SQLiteStore) preparedRow {
	t.Helper()
	var r preparedRow
	if err := s.DB().QueryRowContext(t.Context(), `SELECT status,leased_by,leased_at,lease_expires_at,lease_generation,run_attempt,external_effect_recovery_state FROM task_queue`).Scan(&r.Status, &r.Owner, &r.At, &r.Expiry, &r.Generation, &r.Attempt, &r.EffectState); err != nil {
		t.Fatal(err)
	}
	return r
}
func TestPreparedLeaseRollbackPreservesGeneration(t *testing.T) {
	testExpiredEffectEligibility(t, testPreparedLeaseRollbackPreservesGeneration)
}

func testPreparedLeaseRollbackPreservesGeneration(t *testing.T, nonManaged bool) {
	for _, expired := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "expired"}[expired], func(t *testing.T) {
			s := newTestStore(t)
			s.DB().SetMaxOpenConns(1)
			l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"codex", "engine"})
			configureEffectExpiryControl(l, nonManaged)
			now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := l.ConfigureLeaseClock(time.Second, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			if err := l.Enqueue(t.Context(), runQueueInput()); err != nil {
				t.Fatal(err)
			}
			var original *QueueLeaseRecord
			if expired {
				var err error
				if original, err = l.LeaseTask(t.Context()); err != nil {
					t.Fatal(err)
				}
				now = now.Add(2 * time.Second)
			}
			before := readPreparedRow(t, s)
			cached := maps.Clone(l.activeRows)
			cause := errors.New("preparation rejected")
			called := false
			var stale executor.LeaseRef
			_, err := l.LeaseTaskPrepared(t.Context(), s, func(_ context.Context, tx storage.Store, rec *QueueLeaseRecord) error {
				called = true
				stale = rec.Run.Lease
				if !IsTransaction(tx) {
					t.Error("preparation has no local transaction")
				}
				return cause
			})
			if !called || !errors.Is(err, cause) {
				if expired && !nonManaged {
					if called {
						t.Fatalf("unclassified grant reached preparation or changed: %v", err)
					}
					assertEffectExpiryHeld(t, s, original, nil, err)
					before.Generation++
					before.EffectState = "held"
					if !reflect.DeepEqual(before, readPreparedRow(t, s)) {
						t.Fatal("expiry changed queue facts beyond the retirement fence and hold")
					}
					return
				}
				t.Fatalf("preparation not reached/refused: %v", err)
			}
			if after := readPreparedRow(t, s); !reflect.DeepEqual(before, after) {
				t.Errorf("rollback changed historical grant: before=%+v after=%+v", before, after)
			}
			if !maps.Equal(cached, l.activeRows) {
				t.Error("rolled-back preparation changed cached grants")
			}
			next, err := l.LeaseTask(t.Context())
			if err != nil {
				t.Fatalf("rolled back candidate cannot be acquired: %v", err)
			}
			if next.Run.Attempt != before.Attempt+1 {
				t.Error("failed preparation consumed attempt")
			}
			if next.Run.Lease != stale {
				t.Error("uncommitted generation was not restored exactly")
			}
		})
	}
}

func TestPreparedLeaseStaleAcquisitionCannotChangeSuccessor(t *testing.T) {
	testExpiredEffectEligibility(t, testPreparedLeaseStaleAcquisitionCannotChangeSuccessor)
}

func testPreparedLeaseStaleAcquisitionCannotChangeSuccessor(t *testing.T, nonManaged bool) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "old", []string{"codex", "engine"})
	next := NewSQLiteTaskLeaser(s.DB(), "next", []string{"codex", "engine"})
	now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	configureEffectExpiryControl(l, nonManaged)
	for _, authority := range []*SQLiteTaskLeaser{l, next} {
		if err := authority.ConfigureLeaseClock(time.Second, func() time.Time { return now }); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	old, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	_, err = l.LeaseTaskPrepared(t.Context(), s, func(context.Context, storage.Store, *QueueLeaseRecord) error {
		return errors.New("reject expired candidate")
	})
	if err == nil {
		t.Fatal("preparation accepted")
	}
	successor, err := next.LeaseTask(t.Context())
	if !nonManaged {
		assertEffectExpiryHeld(t, s, old, successor, err)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	before := readPreparedRow(t, s)
	// Neither delayed completion nor compensation for the old acquisition may
	// restore its snapshot over a committed successor.
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: old.Run, Lease: old.Run.Lease, TaskID: old.TaskID})
	if err := l.WithLeaseMutation(ctx, s, false, func(context.Context, storage.Store) error { t.Error("stale callback entered"); return nil }); !errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("stale acquisition admitted: %v", err)
	}
	if err := l.DeclineLease(ctx, old.Run.Lease); !errors.Is(err, executor.ErrLeaseLost) {
		t.Errorf("stale decline admitted: %v", err)
	}
	if after := readPreparedRow(t, s); !reflect.DeepEqual(before, after) {
		t.Error("stale acquisition changed newer generation")
	}
	if _, err := next.RenewLease(t.Context(), successor.Run.Lease); err != nil {
		t.Fatal("successor cannot renew:", err)
	}
}

// The wrapper resumes a competing poll after native rollback releases the
// writer but before the rejected caller can return. This exposes any later
// snapshot-restoration UPDATE that could overwrite the successor.
type afterPreparedRollback struct {
	storage.Store
	after func()
}

func (s afterPreparedRollback) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	err := s.Store.WithTx(ctx, fn)
	if err != nil {
		s.after()
	}
	return err
}
func TestPreparedLeaseRollbackCannotRestoreOverSuccessor(t *testing.T) {
	testExpiredEffectEligibility(t, testPreparedLeaseRollbackCannotRestoreOverSuccessor)
}

func testPreparedLeaseRollbackCannotRestoreOverSuccessor(t *testing.T, nonManaged bool) {
	s := newTestStore(t)
	old := NewSQLiteTaskLeaser(s.DB(), "old", []string{"codex", "engine"})
	next := NewSQLiteTaskLeaser(s.DB(), "next", []string{"codex", "engine"})
	now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	configureEffectExpiryControl(old, nonManaged)
	for _, l := range []*SQLiteTaskLeaser{old, next} {
		if err := l.ConfigureLeaseClock(time.Second, func() time.Time { return now }); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	original, err := old.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	if !nonManaged {
		predecessor := readPreparedRow(t, s)
		_, err := old.LeaseTaskPrepared(t.Context(), s, func(context.Context, storage.Store, *QueueLeaseRecord) error {
			t.Error("unclassified predecessor reached preparation")
			return nil
		})
		assertEffectExpiryHeld(t, s, original, nil, err)
		predecessor.Generation++
		predecessor.EffectState = "held"
		if !reflect.DeepEqual(predecessor, readPreparedRow(t, s)) {
			t.Fatal("expiry changed predecessor facts beyond the retirement fence and hold")
		}
		return
	}
	var successor *QueueLeaseRecord
	var committed preparedRow
	wrapper := afterPreparedRollback{Store: s, after: func() {
		var err error
		successor, err = next.LeaseTask(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		committed = readPreparedRow(t, s)
	}}
	cause := errors.New("reject provisional grant")
	_, err = old.LeaseTaskPrepared(t.Context(), wrapper, func(context.Context, storage.Store, *QueueLeaseRecord) error { return cause })
	if !errors.Is(err, cause) || successor == nil {
		t.Fatal("rollback/competitor control did not run")
	}
	if got := readPreparedRow(t, s); !reflect.DeepEqual(got, committed) {
		t.Fatal("rollback cleanup changed newer generation's live lease")
	}
	if _, err := next.RenewLease(t.Context(), successor.Run.Lease); err != nil {
		t.Fatal("rollback invalidated successor:", err)
	}
}

func TestPreparedLeaseResolutionRequiresFreshTransaction(t *testing.T) {
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"codex", "engine"})
	if err := l.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	rec, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	delete(l.activeRows, rec.RowID)
	injected := false
	trace.Reset(func(_ context.Context, query string) error {
		if query == "begin" {
			injected = true
			return renewalBusyFault{}
		}
		return nil
	})
	_, err = l.ResolvePreparedLease(t.Context(), rec)
	if !injected || err == nil {
		t.Error("resolution read grant without proving a fresh transaction could begin")
	}
	if len(l.activeRows) != 0 {
		t.Error("failed resolution published cached grant")
	}
	trace.Reset(nil)
	reason, err := l.ResolvePreparedLease(t.Context(), rec)
	if err != nil || reason != "" || l.activeRows[rec.RowID] != rec.LeaseGeneration {
		t.Fatalf("resolved grant not published: %s %v", reason, err)
	}
}

func TestPreparedLeaseSamplesClockAfterWriter(t *testing.T) {
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"codex", "engine"})
	before := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	now := before
	if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if err := l.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	trace.Reset(func(_ context.Context, query string) error {
		if RenewalStatementKind(query) == "writer_reservation" {
			now = before.Add(time.Hour)
		}
		return nil
	})
	_, err := l.LeaseTaskPrepared(t.Context(), s, func(context.Context, storage.Store, *QueueLeaseRecord) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	row := readPreparedRow(t, s)
	if row.Expiry == nil {
		t.Fatal("grant has no expiry")
	}
	expiry, err := timefmt.Parse(*row.Expiry)
	if err != nil {
		t.Fatal(err)
	}
	if !expiry.Equal(now.Add(time.Minute)) {
		t.Error("grant clock was sampled before writer serialization")
	}
}
