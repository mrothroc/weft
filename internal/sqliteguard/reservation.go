package sqliteguard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// Reservation is a short-lived owner-native writer reservation. It exposes no
// SQL handle. It protects a fresh source classification continuously until the
// same writer commits the durable fence; it is not post-Begin writer custody.
type Reservation struct {
	mu         sync.Mutex
	owner      *Owner
	connection *sql.Conn
}

func (o *Owner) Reserve(ctx context.Context) (*Reservation, error) {
	c, e := o.db.Conn(OwnerReadContext(ctx))
	if e != nil {
		return nil, e
	}
	discarded, e := beginImmediateWithin(ctx, c)
	if e != nil {
		if discarded {
			return nil, e
		}
		return nil, errors.Join(e, c.Close())
	}
	return &Reservation{owner: o, connection: c}, nil
}

// beginImmediateWithin takes SQLite's source reservation on c, bounding the
// wait by the earlier of ctx's deadline and c's own busy_timeout. SQLite's
// default busy handler waits out busy_timeout and ignores sqlite3_interrupt,
// so a caller's deadline cannot shorten the wait. The handler is set aside for
// a Go retry loop along SQLite's own ladder, restored on every path, and a
// connection whose restore fails is discarded rather than returned to the pool
// with a changed handler. It reports whether c was discarded; a discarded c
// must not be closed. Contention that outlasts ctx returns a
// *ReservationContentionError; an exhausted budget returns the native
// SQLITE_BUSY unchanged.
func beginImmediateWithin(ctx context.Context, c *sql.Conn) (discarded bool, err error) {
	var busyTimeout int
	if err = c.QueryRowContext(OwnerReadContext(ctx), "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		return false, err
	}
	defer func() {
		if discarded {
			return
		}
		restore, cancel := context.WithTimeout(OwnerReadContext(context.WithoutCancel(ctx)), time.Second)
		defer cancel()
		if _, e := c.ExecContext(restore, fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeout)); e != nil {
			discarded = true
			err = errors.Join(err, e)
			if rawErr := c.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(rawErr, driver.ErrBadConn) {
				err = errors.Join(err, rawErr)
			}
		}
	}()
	if _, err = c.ExecContext(OwnerReadContext(ctx), "PRAGMA busy_timeout=0"); err != nil {
		return false, err
	}
	// SQLite's own busy ladder, re-run in Go so ctx can interrupt the wait.
	ladder := [...]time.Duration{time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond}
	budget := time.Duration(busyTimeout) * time.Millisecond
	start := time.Now()
	observedContention := false
	for attempt := 0; ; attempt++ {
		if err = beginImmediateAttempt(ctx, c); err == nil {
			return false, nil
		}
		if !IsContention(err) {
			// A deadline that lands inside ExecContext makes modernc return
			// ctx.Err() instead of SQLITE_BUSY. When an earlier attempt in this
			// loop already proved contention, the wait was real and the expiry
			// is contention, not a pristine context error.
			if observedContention && ctx.Err() != nil {
				return false, &ReservationContentionError{Err: ctx.Err()}
			}
			return false, err
		}
		observedContention = true
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, &ReservationContentionError{Err: ctxErr}
		}
		delay := ladder[len(ladder)-1]
		if attempt < len(ladder) {
			delay = ladder[attempt]
		}
		if budget <= 0 {
			return false, err
		}
		if remaining := budget - time.Since(start); delay > remaining {
			delay = remaining
		}
		if delay <= 0 {
			return false, err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, &ReservationContentionError{Err: ctx.Err()}
		case <-timer.C:
		}
	}
}

// beginImmediateAttempt runs one BEGIN IMMEDIATE attempt against c under ctx.
// It is a package-level seam so a test can reproduce the caller's deadline
// landing inside ExecContext after the loop has already observed contention;
// production always executes the statement. Tests overriding it must not run in
// parallel and must restore the previous value with t.Cleanup.
var beginImmediateAttempt = func(ctx context.Context, c *sql.Conn) error {
	_, err := c.ExecContext(OwnerReadContext(ctx), `BEGIN IMMEDIATE`)
	return err
}

func (r *Reservation) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.connection == nil {
		return nil
	}
	c := r.connection
	r.connection = nil
	_, e := c.ExecContext(OwnerReadContext(context.Background()), `ROLLBACK`)
	return errors.Join(e, c.Close())
}
func (r *Reservation) finish(ctx context.Context, fn func(*sql.Conn) (*Session, error)) (*Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.connection == nil {
		return nil, ErrConflict
	}
	session, e := fn(r.connection)
	if e != nil {
		return nil, e
	}
	if _, e = r.connection.ExecContext(OwnerReadContext(ctx), `COMMIT`); e != nil {
		return nil, e
	}
	c := r.connection
	r.connection = nil
	return session, c.Close()
}

// Begin commits the existing metadata-only owner plan on this reservation.
// Administrative transport sessions use BeginSession for their additional
// durable session binding and original response/checkpoint receipt.
func (r *Reservation) Begin(ctx context.Context, plan Plan) (*Session, error) {
	return r.finish(ctx, func(c *sql.Conn) (*Session, error) { return r.owner.beginOn(OwnerReadContext(ctx), c, plan) })
}
func (r *Reservation) BeginSession(ctx context.Context, plan Plan, p public.MaintenanceRequest) (*Session, error) {
	return r.finish(ctx, func(c *sql.Conn) (*Session, error) { return r.owner.beginSessionOn(OwnerReadContext(ctx), c, plan, p) })
}
