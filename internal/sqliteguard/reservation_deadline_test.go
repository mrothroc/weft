package sqliteguard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stagedDeadlineContext lets a test observe a deadline exactly when it chooses.
// Done never closes and Deadline is never set: only Err changes, at the moment
// the seam stages it, so the race with ExecContext is deterministic rather than
// load-dependent.
type stagedDeadlineContext struct {
	context.Context
	expired atomic.Bool
}

func (c *stagedDeadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *stagedDeadlineContext) Done() <-chan struct{}       { return nil }
func (c *stagedDeadlineContext) Err() error {
	if c.expired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

// A deadline that lands inside ExecContext is replaced by modernc with ctx.Err()
// rather than SQLITE_BUSY. When an earlier attempt in the same wait already
// observed contention, that expiry is still contention and must be typed.
func TestReserveDeadlineInsideContendedAttemptIsContention(t *testing.T) {
	db, path := reserveFixture(t)
	holdReservation(t, path)
	staged := &stagedDeadlineContext{Context: t.Context()}
	attempts := 0
	previous := beginImmediateAttempt
	beginImmediateAttempt = func(ctx context.Context, c *sql.Conn) error {
		attempts++
		if attempts == 1 {
			// The hold makes this a real SQLITE_BUSY, so contention was observed
			// before the deadline landed.
			_, err := c.ExecContext(OwnerReadContext(ctx), `BEGIN IMMEDIATE`)
			return err
		}
		// The deadline lands inside this ExecContext and modernc returns ctx.Err().
		staged.expired.Store(true)
		return ctx.Err()
	}
	t.Cleanup(func() { beginImmediateAttempt = previous })

	reservation, err := NewOwner(db, Config{}).Reserve(staged)
	var contended *ReservationContentionError
	if reservation != nil || !errors.As(err, &contended) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline inside a contended BEGIN IMMEDIATE = %v; want reservation contention", err)
	}
	if attempts < 2 {
		t.Fatalf("attempts = %d; want the contended attempt then the expired one", attempts)
	}
	assertPooledBusyTimeout(t, db)
}

// An expiry with no contention ever observed is only a deadline: the first
// attempt must not be typed as contention, and WithSourceFileEffect keeps its
// own reservationHeld fallback for that case.
func TestReserveDeadlineWithoutObservedContentionIsNotContention(t *testing.T) {
	db, _ := reserveFixture(t)
	staged := &stagedDeadlineContext{Context: t.Context()}
	attempts := 0
	previous := beginImmediateAttempt
	beginImmediateAttempt = func(ctx context.Context, c *sql.Conn) error {
		attempts++
		staged.expired.Store(true)
		return ctx.Err()
	}
	t.Cleanup(func() { beginImmediateAttempt = previous })

	reservation, err := NewOwner(db, Config{}).Reserve(staged)
	var contended *ReservationContentionError
	if reservation != nil || !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &contended) {
		t.Fatalf("expired first attempt with no observed contention = %v; want a plain deadline", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d; want a single attempt", attempts)
	}
	assertPooledBusyTimeout(t, db)
}

// A guard-wrapped connection with an enabled Boundary must still restore its
// busy_timeout after Reserve. The deferred restore PRAGMA runs inside the held
// reservation, so it needs the owner-read context; otherwise the boundary's
// read path can refuse it, fail the restore and discard the connection.
func TestReserveOnEnabledBoundaryRestoresBusyTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owner.db")
	db, boundary, err := Open(path, "owner_control", []string{"PRAGMA busy_timeout=1234"})
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	boundary.Enable()
	reservation, err := NewOwner(db, Config{}).Reserve(t.Context())
	if err != nil {
		t.Fatalf("reserve on an enabled boundary = %v; want success", err)
	}
	if err = reservation.Close(); err != nil {
		t.Fatal(err)
	}
	c, err := db.Conn(OwnerReadContext(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var busy int
	if err = c.QueryRowContext(OwnerReadContext(t.Context()), "PRAGMA busy_timeout").Scan(&busy); err != nil {
		t.Fatal(err)
	}
	if busy != 1234 {
		t.Fatalf("pooled busy_timeout = %d; want the connection's restored 1234", busy)
	}
}

// reserveFixture opens a one-connection pool whose own busy_timeout is 1234,
// so a caller can tell the connection's handler from SQLite's default.
func reserveFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE records(id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA busy_timeout=1234`); err != nil {
		t.Fatal(err)
	}
	return db, path
}

func assertPooledBusyTimeout(t *testing.T, db *sql.DB) {
	t.Helper()
	var timeout int
	if err := db.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != 1234 {
		t.Fatalf("pooled busy_timeout = %d; want the connection's own 1234", timeout)
	}
}

// A held reservation must not outlast the caller's deadline: SQLite's busy
// handler ignores sqlite3_interrupt, so the wait has to run in Go.
func TestReserveHeldShortDeadlineHonoursDeadline(t *testing.T) {
	const deadline, epsilon = 300 * time.Millisecond, 250 * time.Millisecond
	db, path := reserveFixture(t)
	holdReservation(t, path)
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	defer cancel()
	start := time.Now()
	reservation, err := NewOwner(db, Config{}).Reserve(ctx)
	elapsed := time.Since(start)
	var held *ReservationContentionError
	if reservation != nil || !errors.As(err, &held) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held reservation under a deadline = %v; want reservation contention", err)
	}
	if elapsed > deadline+epsilon {
		t.Fatalf("held reservation returned after %v; want within %v", elapsed, deadline+epsilon)
	}
	assertPooledBusyTimeout(t, db)
}

// With no deadline the wait is bounded by the connection's own busy_timeout,
// and the native SQLITE_BUSY is preserved rather than a typed contention.
func TestReserveHeldExhaustsBusyTimeout(t *testing.T) {
	db, path := reserveFixture(t)
	holdReservation(t, path)
	start := time.Now()
	reservation, err := NewOwner(db, Config{}).Reserve(context.Background())
	elapsed := time.Since(start)
	var held *ReservationContentionError
	if reservation != nil || !IsContention(err) || errors.As(err, &held) {
		t.Fatalf("held reservation with no deadline = %v; want native busy", err)
	}
	if elapsed < 1234*time.Millisecond || elapsed > 1234*time.Millisecond+500*time.Millisecond {
		t.Fatalf("held reservation waited %v; want about the connection's 1234ms busy_timeout", elapsed)
	}
	assertPooledBusyTimeout(t, db)
}

func TestReserveFreeAcquiresAndReleases(t *testing.T) {
	db, path := reserveFixture(t)
	reservation, err := NewOwner(db, Config{}).Reserve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Another connection cannot take the reservation while it is held.
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	c, err := other.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.ExecContext(t.Context(), `PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); !IsContention(err) {
		t.Fatalf("reservation not held: %v", err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	if err = reservation.Close(); err != nil {
		t.Fatal(err)
	}
	assertPooledBusyTimeout(t, db)
}

// A typed contention result is terminal: re-probing would take the source
// reservation a second time and re-run PRAGMA busy_timeout=0. A held
// reservation under a deadline must reach the caller without the probe.
type countingProbeConnection struct {
	driverConnection
	zeroSets int
}

func (c *countingProbeConnection) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if q == "PRAGMA busy_timeout=0" {
		c.zeroSets++
	}
	return c.driverConnection.ExecContext(ctx, q, args)
}

func TestSourceFileEffectTypedContentionSkipsProbe(t *testing.T) {
	db, conn, wrapped := testConnection(t)
	var path string
	if err := conn.QueryRowContext(OwnerReadContext(t.Context()), `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), "PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	counter := &countingProbeConnection{driverConnection: wrapped.raw}
	wrapped.raw = counter
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	holdReservation(t, path)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := WithSourceFileEffect(ctx, db, noop, func() error { return nil })
	var held *ReservationContentionError
	if !errors.As(err, &held) {
		t.Fatalf("held reservation under a deadline = %v; want reservation contention", err)
	}
	if counter.zeroSets != 1 {
		t.Fatalf("busy_timeout=0 executions = %d; want the reservation's one and no probe", counter.zeroSets)
	}
}

type failRestoreConnection struct{ driverConnection }

func (c *failRestoreConnection) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if q == "PRAGMA busy_timeout=1234" {
		return nil, errors.New("busy_timeout restore refused")
	}
	return c.driverConnection.ExecContext(ctx, q, args)
}

// A failed restore must discard the connection: returning it to the pool would
// leak the zero busy_timeout the wait loop installed.
func TestReserveRestoreFailureDiscardsConnection(t *testing.T) {
	db, conn, wrapped := testConnection(t)
	if _, err := conn.ExecContext(t.Context(), "PRAGMA busy_timeout=1234"); err != nil {
		t.Fatal(err)
	}
	failing := &failRestoreConnection{driverConnection: wrapped.raw}
	wrapped.raw = failing
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	reservation, err := NewOwner(db, Config{}).Reserve(t.Context())
	if reservation != nil || err == nil {
		t.Fatalf("restore failure = %v, reservation=%v; want an error", err, reservation)
	}
	if !strings.Contains(err.Error(), "busy_timeout restore refused") {
		t.Fatalf("restore failure lost its cause: %v", err)
	}
	fresh, err := db.Conn(t.Context())
	if err != nil {
		t.Fatalf("discarded connection leaked pool slot: %v", err)
	}
	defer func() { _ = fresh.Close() }()
	var reused *connection
	if err = fresh.Raw(func(raw any) error {
		var ok bool
		reused, ok = raw.(*connection)
		if !ok {
			return errors.New("unexpected connection")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if reused == wrapped {
		t.Fatal("connection with a failed restore was returned to the pool")
	}
}
