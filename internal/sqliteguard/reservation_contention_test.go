package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// holdReservation opens path on a separate pool and takes the source
// reservation (BEGIN IMMEDIATE) until the test ends.
func holdReservation(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = c.ExecContext(context.Background(), `ROLLBACK`)
		_ = c.Close()
		_ = db.Close()
	})
}

func contentionDB(t *testing.T, busyTimeout string) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout("+busyTimeout+")")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err = db.Exec(`CREATE TABLE records(id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	return path, db
}

func noop(context.Context, *sql.Conn) error { return nil }

// A deadline that expires while another owner holds the source reservation is
// contention, reported as a typed fact. A deadline with no holder is only a
// deadline.
func TestSourceFileEffectReportsReservationContention(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		path, db := contentionDB(t, "5000")
		holdReservation(t, path)
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		effects := 0
		err := WithSourceFileEffect(ctx, db, noop, func() error { effects++; return nil })
		var held *ReservationContentionError
		if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &held) || effects != 0 {
			t.Fatalf("held reservation under a deadline = %v (effects=%d); want the deadline with reservation contention", err, effects)
		}
	})
	t.Run("free", func(t *testing.T) {
		_, db := contentionDB(t, "5000")
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		err := WithSourceFileEffect(ctx, db, noop, func() error { return nil })
		var held *ReservationContentionError
		if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &held) {
			t.Fatalf("free reservation under an expired deadline = %v; want only the deadline", err)
		}
	})
}

func TestSourceWALReportsReservationContention(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		path, db := contentionDB(t, "0")
		holdReservation(t, path)
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		err := WithSourceWAL(ctx, db, noop)
		var held *ReservationContentionError
		if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &held) {
			t.Fatalf("held reservation during WAL conversion = %v; want the deadline with reservation contention", err)
		}
	})
	t.Run("free", func(t *testing.T) {
		_, db := contentionDB(t, "0")
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		err := WithSourceWAL(ctx, db, noop)
		var held *ReservationContentionError
		if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &held) {
			t.Fatalf("free reservation under an expired deadline = %v; want only the deadline", err)
		}
	})
}

// The probe keeps nothing it touches: after either outcome the pooled
// connection still has its own busy_timeout (1234 here, which a fresh
// connection would not have), and no reservation outlives the call.
func TestReservationProbeRestoresConnectionAndReleasesReservation(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := map[bool]string{false: "free", true: "held"}[held]
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			db.SetMaxOpenConns(1)
			if _, err = db.Exec(`CREATE TABLE records(id INTEGER)`); err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`PRAGMA busy_timeout=1234`); err != nil {
				t.Fatal(err)
			}
			if held {
				holdReservation(t, path)
			}
			if got := reservationHeld(t.Context(), db); got != held {
				t.Fatalf("reservationHeld = %v, want %v", got, held)
			}
			var timeout int
			if err = db.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil || timeout != 1234 {
				t.Fatalf("busy_timeout after the probe = %d (%v), want the connection's own 1234", timeout, err)
			}
			if held {
				return
			}
			other, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Close() }()
			c, err := other.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			if _, err = c.ExecContext(t.Context(), `PRAGMA busy_timeout=0`); err != nil {
				t.Fatal(err)
			}
			if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
				t.Fatalf("the probe kept the reservation: %v", err)
			}
			if _, err = c.ExecContext(t.Context(), `ROLLBACK`); err != nil {
				t.Fatal(err)
			}
		})
	}
}
