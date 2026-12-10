package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
)

// expiringContext reports expiry from its (after+1)th Err call onward, so a
// deadline can be placed deterministically at each step of an operation.
type expiringContext struct {
	context.Context
	after     int
	calls     atomic.Int64
	done      chan struct{}
	closeOnce sync.Once
}

func expiresAfter(after int) *expiringContext {
	return &expiringContext{Context: context.Background(), after: after, done: make(chan struct{})}
}

func (c *expiringContext) Err() error {
	if c.calls.Add(1) <= int64(c.after) {
		return nil
	}
	c.closeOnce.Do(func() { close(c.done) })
	return context.DeadlineExceeded
}
func (c *expiringContext) Done() <-chan struct{} { return c.done }
func (c *expiringContext) Deadline() (time.Time, bool) {
	return time.Now().Add(time.Hour), true
}

// expiringContext.Err is reached from more than one goroutine, so closing done
// must happen exactly once. A select/close that two goroutines can both enter
// panics with "close of closed channel"; the race detector also reports the
// unsynchronised call counter. The burst is repeated because the window between
// the select and the close is tiny, so one burst may miss the overlap.
func TestExpiringContextErrConcurrent(t *testing.T) {
	const (
		bursts   = 128
		perBurst = 512
	)
	for burst := 0; burst < bursts; burst++ {
		ctx := expiresAfter(0)
		start := make(chan struct{})
		var wg sync.WaitGroup
		var closedTwice atomic.Bool
		wg.Add(perBurst)
		for i := 0; i < perBurst; i++ {
			go func() {
				defer wg.Done()
				defer func() {
					if recover() != nil {
						closedTwice.Store(true)
					}
				}()
				<-start
				if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("Err() = %v; want context.DeadlineExceeded", err)
				}
			}()
		}
		close(start)
		wg.Wait()
		if closedTwice.Load() {
			t.Fatalf("Err() closed Done more than once (burst %d)", burst)
		}
		select {
		case <-ctx.Done():
		default:
			t.Fatalf("Err() reported expiry but Done() is not closed (burst %d)", burst)
		}
	}
}

// A deadline with no other owner holding anything is the caller's deadline.
// "Owner busy; retry the same admission key" is reserved for contention.
func TestFileEffectDeadlineWithoutContentionIsNotBusy(t *testing.T) {
	s, _ := journalFixture(t)
	for after := 0; after < 8; after++ {
		err := s.withFileEffect(expiresAfter(after), false, func() error { return nil })
		if err != nil && (errors.Is(err, ErrEffectBusy) || !errors.Is(err, context.DeadlineExceeded)) {
			t.Fatalf("deadline after %d checks = %v; want only the deadline", after, err)
		}
	}
}

func TestEnableWALDeadlineWithoutContentionIsNotBusy(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := New(filepath.Join(dir, "daemon.db"))
	if _, _, err = s.Resolve(t.Context(), candidate(), func() string { return "journal-run" }); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := db.QueryRow("PRAGMA main.journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("fixture journal mode = %q, %v", mode, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for after := 0; after < 12; after++ {
		if _, err := s.EnableWAL(expiresAfter(after)); err != nil && (errors.Is(err, ErrEffectBusy) || !errors.Is(err, context.DeadlineExceeded)) {
			t.Fatalf("WAL conversion with a deadline after %d checks = %v; want only the deadline", after, err)
		}
	}
}

// Real contention keeps the busy refusal on both preparation lock paths:
// another connection holds the source reservation past a short deadline.
func TestPreparationLocksReservationContentionIsBusy(t *testing.T) {
	s, _ := journalFixture(t)
	request := prepRequest(t, "held")
	var p daemonproto.WorkSessionReserveParams
	if err := json.Unmarshal(request, &p); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), request, time.Now()); err != nil {
		t.Fatal(err)
	}
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.ExecContext(t.Context(), `ROLLBACK`) }()
	for name, lock := range map[string]func(context.Context) error{
		"WithPreparationLock": func(ctx context.Context) error {
			return New(s.path).WithPreparationLock(ctx, p.PreparationID, func() error { return errors.New("lock admitted under a held reservation") })
		},
		"LockSchedulerSubmission": func(ctx context.Context) error {
			unlock, err := New(s.path).LockSchedulerSubmission(ctx, p.PreparationID)
			if unlock != nil {
				return errors.Join(errors.New("lock admitted under a held reservation"), unlock())
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			if err := lock(ctx); !errors.Is(err, ErrEffectBusy) {
				t.Fatalf("held source reservation under %s = %v; want busy", name, err)
			}
		})
	}
}

// A caller's deadline bounds the wait for a held source reservation: SQLite's
// busy handler ignores interrupts, so the wait must not be left to busy_timeout.
// The pooled connection keeps its own busy_timeout afterwards.
func TestHeldReservationShortDeadlineReturnsWithinDeadline(t *testing.T) {
	const deadline, epsilon = 300 * time.Millisecond, 250 * time.Millisecond
	s, _ := journalFixture(t)
	request := prepRequest(t, "held-deadline")
	var p daemonproto.WorkSessionReserveParams
	if err := json.Unmarshal(request, &p); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), request, time.Now()); err != nil {
		t.Fatal(err)
	}
	holder, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	c, err := holder.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.ExecContext(t.Context(), `ROLLBACK`) }()
	pooled, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pooled.Close() }()
	pooled.SetMaxOpenConns(1)
	var before int
	if err = pooled.QueryRow(`PRAGMA busy_timeout`).Scan(&before); err != nil || before <= int(deadline/time.Millisecond) {
		t.Fatalf("pooled busy_timeout = %d (%v); want one longer than the deadline", before, err)
	}
	for _, tc := range []struct {
		name string
		call func(context.Context) error
		busy func(error) bool
	}{
		{"WithSourceFileEffect", func(ctx context.Context) error {
			return sqliteguard.WithSourceFileEffect(ctx, pooled, func(context.Context, *sql.Conn) error { return nil }, func() error {
				return errors.New("effect admitted under a held reservation")
			})
		}, func(err error) bool {
			var held *sqliteguard.ReservationContentionError
			return errors.As(err, &held)
		}},
		{"LockSchedulerSubmission", func(ctx context.Context) error {
			unlock, err := New(s.path).LockSchedulerSubmission(ctx, p.PreparationID)
			if unlock != nil {
				return errors.Join(errors.New("lock admitted under a held reservation"), unlock())
			}
			return err
		}, func(err error) bool { return errors.Is(err, ErrEffectBusy) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			start := time.Now()
			err := tc.call(ctx)
			elapsed := time.Since(start)
			if !tc.busy(err) {
				t.Errorf("held source reservation = %v; want busy", err)
			}
			if elapsed > deadline+epsilon {
				t.Errorf("held source reservation returned after %v; want within %v", elapsed, deadline+epsilon)
			}
			var after int
			if err := pooled.QueryRow(`PRAGMA busy_timeout`).Scan(&after); err != nil || after != before {
				t.Errorf("pooled busy_timeout after the call = %d (%v); want %d", after, err, before)
			}
		})
	}
}
