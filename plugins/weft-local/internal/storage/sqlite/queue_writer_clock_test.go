package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var leaseClockPaths = []string{"WithLeaseMutation", "RenewLease", "DeclineLease"}

func leaseClockFixture(t *testing.T) (*SQLiteStore, *SQLiteTaskLeaser, *QueueLeaseRecord, *RenewalSQLTrace, *sql.DB, *atomic.Int64) {
	t.Helper()
	store, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	leaser := NewSQLiteTaskLeaser(store.DB(), "holder", []string{"codex", "engine"})
	clock := new(atomic.Int64)
	clock.Store(time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC).UnixNano())
	if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return time.Unix(0, clock.Load()).UTC() }); err != nil {
		t.Fatal(err)
	}
	if err := leaser.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	grant, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var sequence int
	var name, path string
	if err := store.DB().QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	foreign, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	foreign.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := foreign.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := foreign.ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	trace.Reset(nil)
	return store, leaser, grant, trace, foreign, clock
}

type leaseClockResult struct {
	ack      worker.LeaseRenewal
	err      error
	called   bool
	notified bool
}

func runLeaseClockPath(ctx context.Context, path string, store *SQLiteStore, leaser *SQLiteTaskLeaser, grant *QueueLeaseRecord) leaseClockResult {
	result := leaseClockResult{}
	ctx = renewalGrantContext(ctx, grant)
	switch path {
	case "WithLeaseMutation":
		result.err = leaser.WithLeaseMutation(ctx, store, false, func(_ context.Context, scoped storage.Store) error {
			result.called = true
			if !AfterCommit(scoped, func() { result.notified = true }) {
				return errors.New("missing mutation transaction")
			}
			_, err := scoped.(*txStore).tx.ExecContext(ctx, "UPDATE task_queue SET priority=priority+1 WHERE id=?", grant.RowID)
			return err
		})
	case "RenewLease":
		result.ack, result.err = leaser.RenewLease(ctx, grant.Run.Lease)
	case "DeclineLease":
		result.err = leaser.DeclineLease(ctx, grant.Run.Lease)
	default:
		panic("unknown lease clock path: " + path)
	}
	return result
}

type leaseClockRow struct {
	expiry, generation, owner, status string
	priority                          int
}

func readLeaseClockRow(t *testing.T, store *SQLiteStore, ref executor.LeaseRef) leaseClockRow {
	t.Helper()
	var row leaseClockRow
	if err := store.DB().QueryRowContext(t.Context(), "SELECT CAST(lease_expires_at AS TEXT),lease_generation,leased_by,status,priority FROM task_queue WHERE id=?", ref.Token).Scan(&row.expiry, &row.generation, &row.owner, &row.status, &row.priority); err != nil {
		t.Fatal(err)
	}
	return row
}

func requireClockExpiry(t *testing.T, err error, grant *QueueLeaseRecord) {
	t.Helper()
	var lost *executor.LeaseLostError
	if !errors.Is(err, executor.ErrLeaseLost) || !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossExpired || lost.Loss.Lease != grant.Run.Lease || lost.Loss.TaskID != grant.TaskID {
		t.Errorf("expiry after writer acquisition must be typed expired lease loss with captured identity: %v", err)
	}
	var transient *executor.RenewalTransientError
	if errors.As(err, &transient) || RenewalStoreCategory(err) == "store_busy" {
		t.Errorf("expiry after writer acquisition became SQLite contention: %v", err)
	}
}

func TestLeaseAuthoritySamplesAfterWriterSerialization(t *testing.T) {
	for _, path := range leaseClockPaths {
		t.Run(path, func(t *testing.T) { testLeaseWriterBarrier(t, path, time.Minute+500*time.Millisecond) })
	}
}

func TestLeaseAuthorityWriterClockControls(t *testing.T) {
	for _, path := range leaseClockPaths {
		for _, elapsed := range []time.Duration{2 * time.Second, time.Minute} {
			t.Run(fmt.Sprintf("%s/%s", path, elapsed), func(t *testing.T) { testLeaseWriterBarrier(t, path, elapsed) })
		}
	}
}

func testLeaseWriterBarrier(t *testing.T, path string, elapsed time.Duration) {
	t.Helper()
	store, leaser, grant, trace, foreign, clock := leaseClockFixture(t)
	before := readLeaseClockRow(t, store, grant.Run.Lease)
	start := clock.Load()
	clock.Add(int64(time.Second)) // Renewal at the old sample would extend the original expiry.
	tx, err := foreign.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), "UPDATE task_queue SET id=id WHERE 0"); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// On main the clock has already been sampled at this first write. With
	// writer reservation first, the same barrier runs before the clock sample.
	trace.Reset(func(ctx context.Context, query string) error {
		if strings.HasPrefix(query, "update task_queue ") {
			select {
			case <-entered:
			default:
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		return nil
	})
	done := make(chan leaseClockResult, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- runLeaseClockPath(ctx, path, store, leaser, grant)
	}()
	// Always join the operation before the fixture closes its database.
	defer func() { cancel(); _ = tx.Rollback(); unblock(); <-finished }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("operation did not reach first writer barrier")
	}
	clock.Store(start + int64(elapsed))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	unblock()
	var result leaseClockResult
	select {
	case result = <-done:
	case <-ctx.Done():
		t.Fatal("operation failed to finish after writer barrier release")
	}
	after := readLeaseClockRow(t, store, grant.Run.Lease)
	if elapsed >= time.Minute {
		messages := map[string]string{
			"WithLeaseMutation": "WithLeaseMutation admitted mutation after expiry while awaiting writer serialization",
			"RenewLease":        "RenewLease revived expired grant using pre-serialization clock",
			"DeclineLease":      "DeclineLease rewrote expired grant using pre-serialization clock",
		}
		if result.err == nil || result.called || result.notified || after != before {
			t.Errorf("%s: called=%t err=%v before=%+v after=%+v", messages[path], result.called, result.err, before, after)
		}
		requireClockExpiry(t, result.err, grant)
	} else {
		if result.err != nil {
			t.Fatalf("live grant refused after serialization: %v", result.err)
		}
		now := time.Unix(0, clock.Load()).UTC()
		want := before
		switch path {
		case "WithLeaseMutation":
			want.priority++
			if !result.called || !result.notified {
				t.Error("live mutation callback or committed notification missing")
			}
		case "RenewLease":
			want.expiry = timefmt.Format(now.Add(time.Minute))
			if result.ack.Lease != grant.Run.Lease || !result.ack.ServerTime.Equal(now) || !result.ack.ExpiresAt.Equal(now.Add(time.Minute)) {
				t.Errorf("renewal not anchored after serialization: %+v", result.ack)
			}
		case "DeclineLease":
			want.expiry = timefmt.Format(now)
		}
		if after != want {
			t.Errorf("live operation state=%+v want=%+v", after, want)
		}
	}
	leaser.mu.Lock()
	active := leaser.activeRows[grant.RowID]
	leaser.mu.Unlock()
	if path == "DeclineLease" && elapsed < time.Minute {
		if active != "" {
			t.Error("committed decline retained local grant")
		}
	} else if active != grant.LeaseGeneration {
		t.Error("refused or non-decline operation removed local grant")
	}
}

func TestLeaseClockSampleOwnsWriterAndReturnsTypedExpiry(t *testing.T) {
	for _, path := range leaseClockPaths {
		t.Run(path, func(t *testing.T) {
			store, leaser, grant, _, foreign, clock := leaseClockFixture(t)
			probe := func() error {
				_, err := foreign.ExecContext(t.Context(), "UPDATE task_queue SET id=id WHERE 0")
				return err
			}
			if err := probe(); err != nil {
				t.Fatalf("writer probe unavailable before operation: %v", err)
			}
			before := readLeaseClockRow(t, store, grant.Run.Lease)
			samples := 0
			leaser.now = func() time.Time {
				if samples == 0 {
					if err := probe(); RenewalStoreCategory(err) != "store_busy" {
						t.Errorf("%s sampled lease clock without owning SQLite writer: %v", path, err)
					}
				}
				samples++
				return time.Unix(0, clock.Load()).UTC().Add(2 * time.Minute)
			}
			result := runLeaseClockPath(t.Context(), path, store, leaser, grant)
			if samples == 0 {
				t.Error("operation did not sample injected clock")
			}
			requireClockExpiry(t, result.err, grant)
			if result.called || readLeaseClockRow(t, store, grant.Run.Lease) != before {
				t.Error("expired operation changed persisted state")
			}
			if err := probe(); err != nil {
				t.Fatalf("writer not released after expiry refusal: %v", err)
			}
		})
	}
}
