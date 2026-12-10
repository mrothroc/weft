package sqliteguard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// ReservationContentionError reports that the caller's deadline expired while
// another owner held the source reservation. It wraps the deadline error, so
// errors.Is(err, context.DeadlineExceeded) still holds; callers that retry on
// contention may treat it as contention, and a plain expiry never carries it.
type ReservationContentionError struct{ Err error }

func (e *ReservationContentionError) Error() string {
	return "source reservation held by another owner: " + e.Err.Error()
}
func (e *ReservationContentionError) Unwrap() error { return e.Err }

// reservationHeld probes, without waiting, whether another owner holds the
// source reservation. A deadline that fires during SQLite's busy wait leaves no
// SQLITE_BUSY to classify: SQLite waits out busy_timeout, and modernc.org/sqlite
// (v1.45.0 stmt.go:109-112) then replaces the result with ctx.Err().
//
// The probe never keeps what it touches: a reservation it acquires is rolled
// back before it returns, and the connection's busy_timeout is restored on
// every path. If either cleanup fails, the connection is discarded, which
// releases any reservation and never returns a zero busy_timeout to the pool.
// If the holder has already gone, it reports false: contention that was not
// observed is never claimed.
func reservationHeld(ctx context.Context, db *sql.DB) bool {
	// reservationProbeBound bounds each step of the probe, detached from the
	// caller's already expired deadline.
	const reservationProbeBound = time.Second
	// discardConn closes c through database/sql as a bad connection, so the
	// pool never reuses it.
	discardConn := func(c *sql.Conn) { _ = c.Raw(func(any) error { return driver.ErrBadConn }) }
	detached := OwnerReadContext(context.WithoutCancel(ctx))
	probe, cancel := context.WithTimeout(detached, reservationProbeBound)
	defer cancel()
	outcome := "probe_failed"
	defer func() { slog.Debug("source reservation contention probe", "outcome", outcome) }()
	c, err := db.Conn(probe)
	if err != nil {
		return false
	}
	var busyTimeout int
	if err = c.QueryRowContext(probe, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		discardConn(c)
		return false
	}
	discard := false
	defer func() {
		if !discard {
			cleanup, stop := context.WithTimeout(detached, reservationProbeBound)
			defer stop()
			_, e := c.ExecContext(cleanup, fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeout))
			discard = e != nil
		}
		if discard {
			discardConn(c)
			return
		}
		_ = c.Close()
	}()
	if _, err = c.ExecContext(probe, "PRAGMA busy_timeout=0"); err != nil {
		return false
	}
	if _, err = c.ExecContext(probe, "BEGIN IMMEDIATE"); err == nil {
		outcome = "free"
		cleanup, stop := context.WithTimeout(detached, reservationProbeBound)
		defer stop()
		if _, e := c.ExecContext(cleanup, "ROLLBACK"); e != nil {
			discard = true
		}
		return false
	}
	if IsContention(err) && !errors.Is(err, context.DeadlineExceeded) {
		outcome = "held"
		return true
	}
	return false
}
