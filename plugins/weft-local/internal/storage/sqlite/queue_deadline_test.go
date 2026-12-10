package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func requireAdmissionRows(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("task_queue rows=%d want=%d", count, want)
	}
}

func TestEnqueueDeadlineAtInsert(t *testing.T) {
	for _, offset := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
		t.Run(offset.String(), func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
			deadline := time.Now().UTC().Add(time.Hour)
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			defer cancel()
			l.now = func() time.Time { return deadline.Add(offset) }
			err := l.Enqueue(ctx, runQueueInput())
			if ctx.Err() != nil {
				t.Fatal("real context timer obscured the injected-clock assertion")
			}
			if offset < 0 {
				if err != nil {
					t.Fatal(err)
				}
				requireAdmissionRows(t, s.DB(), 1)
			} else {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("late insert error=%v want DeadlineExceeded", err)
				}
				requireAdmissionRows(t, s.DB(), 0)
			}
		})
	}
}

func TestEnqueueDeadlineBeforeCommit(t *testing.T) {
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	deadline := time.Now().UTC().Add(time.Hour)
	now := deadline.Add(-time.Nanosecond)
	l.now = func() time.Time { return now }
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	trace.Reset(func(_ context.Context, query string) error {
		if strings.HasPrefix(query, "insert into task_queue(") {
			now = deadline
		}
		return nil
	})
	err := l.Enqueue(ctx, runQueueInput())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("insert crossed deadline: %v", err)
	}
	requireAdmissionRows(t, s.DB(), 0)
}

func TestEnqueueDeadlineClockOwnsWriter(t *testing.T) {
	s := newTestStore(t)
	var sequence int
	var name, path string
	if err := s.DB().QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	foreign, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := foreign.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := foreign.Exec("PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	deadline := time.Now().UTC().Add(time.Hour)
	samples := 0
	l.now = func() time.Time {
		samples++
		if _, err := foreign.Exec("UPDATE task_queue SET priority=priority WHERE 0"); err == nil {
			t.Error("deadline clock sampled before writer reservation")
		}
		return deadline.Add(-time.Nanosecond)
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	if err := l.Enqueue(ctx, runQueueInput()); err != nil {
		t.Fatal(err)
	}
	if samples < 2 {
		t.Fatalf("deadline samples=%d want insert and pre-commit", samples)
	}
	requireAdmissionRows(t, s.DB(), 1)
}

func TestEnqueueDeadlineReplayRetainsAdmission(t *testing.T) {
	for _, status := range []string{"pending", "leased", "completed", "failed"} {
		t.Run(status, func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
			first := time.Now().UTC().Add(time.Hour)
			now := first.Add(-time.Nanosecond)
			l.now = func() time.Time { return now }
			ctx, cancel := context.WithDeadline(t.Context(), first)
			input := runQueueInput()
			if err := l.Enqueue(ctx, input); err != nil {
				cancel()
				t.Fatal(err)
			}
			cancel() // The accepted reply may have been lost with this caller.
			if _, err := s.DB().Exec("UPDATE task_queue SET status=?", status); err != nil {
				t.Fatal(err)
			}
			var id, digest string
			if err := s.DB().QueryRow("SELECT id, admission_digest FROM task_queue").Scan(&id, &digest); err != nil {
				t.Fatal(err)
			}
			now = first.Add(time.Second)
			retry, stop := context.WithDeadline(t.Context(), first.Add(time.Hour))
			defer stop()
			if err := l.Enqueue(retry, input); err != nil {
				t.Fatal(err)
			}
			requireAdmissionRows(t, s.DB(), 1)
			var gotID, gotDigest, gotStatus string
			if err := s.DB().QueryRow("SELECT id, admission_digest, status FROM task_queue").Scan(&gotID, &gotDigest, &gotStatus); err != nil {
				t.Fatal(err)
			}
			if gotID != id || gotDigest != digest || gotStatus != status {
				t.Fatal("retry changed retained admission")
			}
		})
	}
}

func TestEnqueueDeadlineAfterWriterWait(t *testing.T) {
	for _, expires := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "expired"}[expires], func(t *testing.T) {
			s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
			var sequence int
			var name, path string
			if err := s.DB().QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
				t.Fatal(err)
			}
			foreign, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := foreign.Close(); err != nil {
					t.Error(err)
				}
			})
			tx, err := foreign.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			// Rollback is expected to fail after the transaction commits below.
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec("UPDATE task_queue SET priority=priority WHERE 0"); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().UTC().Add(time.Hour)
			clock := new(atomic.Int64)
			clock.Store(deadline.Add(-time.Second).UnixNano())
			l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
			l.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
			entered, release := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			defer cancel()
			trace.Reset(func(ctx context.Context, query string) error {
				if query == "update task_queue set priority=priority where 0" {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			})
			done := make(chan error, 1)
			go func() { done <- l.Enqueue(ctx, runQueueInput()) }()
			defer func() { cancel(); <-done }()
			watchdog, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			select {
			case <-entered:
			case <-watchdog.Done():
				t.Fatal("writer barrier not reached")
			}
			if expires {
				clock.Store(deadline.UnixNano())
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			close(release)
			select {
			case err := <-done:
				done <- err // Deferred join also covers early failures.
				if expires {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("writer wait admitted expired request: %v", err)
					}
					requireAdmissionRows(t, s.DB(), 0)
				} else {
					if err != nil {
						t.Fatal(err)
					}
					requireAdmissionRows(t, s.DB(), 1)
				}
			case <-watchdog.Done():
				t.Fatal("enqueue did not finish after writer release")
			}
		})
	}
}
