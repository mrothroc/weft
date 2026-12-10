package adhoclease_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

const continuityHeadQuery = "SELECT head FROM adhoc_continuity WHERE id=1"
const continuityFormatQuery = "SELECT value FROM _dispatch_admission_meta WHERE key='attachment_format'"
const continuityCountQuery = "SELECT count(*) FROM _dispatch_admission_meta WHERE key='attachment_provenance'"
const continuityDigestQuery = "SELECT value FROM _dispatch_admission_meta WHERE key='attachment_provenance'"

var continuityQueries = []struct{ name, query string }{
	{"format", continuityFormatQuery}, {"legacy_count", continuityCountQuery},
	{"digest", continuityDigestQuery}, {"head", continuityHeadQuery},
}

type continuityQueryConnector struct {
	path  string
	query func(context.Context, string) (driver.Rows, error, bool)
}

func (c *continuityQueryConnector) Driver() driver.Driver { return &sqlite.Driver{} }
func (c *continuityQueryConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.path)
	if err != nil {
		return nil, err
	}
	return &continuityQueryConn{Conn: conn, query: c.query}, nil
}

type continuityQueryConn struct {
	driver.Conn
	query func(context.Context, string) (driver.Rows, error, bool)
}

func (c *continuityQueryConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if rows, err, handled := c.query(ctx, query); handled {
		return rows, err
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
func (c *continuityQueryConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}
func (c *continuityQueryConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

type emptyContinuityRows struct{}

func (emptyContinuityRows) Columns() []string         { return []string{"value"} }
func (emptyContinuityRows) Close() error              { return nil }
func (emptyContinuityRows) Next([]driver.Value) error { return io.EOF }

func continuityProbeDB(t *testing.T, f *fixture, hook func(context.Context, string) (driver.Rows, error, bool)) *sql.DB {
	t.Helper()
	db := sql.OpenDB(&continuityQueryConnector{path: f.config.Path + "?mode=rw&_pragma=busy_timeout(0)", query: hook})
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func injectContinuityQuery(t *testing.T, f *fixture, selected string, failure func(context.Context) error) (*atomic.Int32, func()) {
	t.Helper()
	calls := &atomic.Int32{}
	db := continuityProbeDB(t, f, func(ctx context.Context, query string) (driver.Rows, error, bool) {
		// Enter the legacy compatibility query without changing healthy metadata.
		if selected == continuityCountQuery && query == continuityFormatQuery {
			return emptyContinuityRows{}, nil, true
		}
		if query == selected {
			calls.Add(1)
			return nil, failure(ctx), true
		}
		return nil, nil, false
	})
	restore := adhoclease.SwapCheckpointWriterForTest(f.store, db)
	var once sync.Once
	finish := func() { once.Do(restore) }
	t.Cleanup(finish)
	return calls, finish
}

// A manually fired caller deadline exercises attribution at the exact query
// boundary. No elapsed-time deadline is needed to reach the selected statement.
type continuityDeadlineContext struct{ context.Context }

func (c continuityDeadlineContext) Err() error {
	if context.Cause(c.Context) == context.DeadlineExceeded {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

func continuityFailureContext(t *testing.T, name string) (context.Context, func() error) {
	t.Helper()
	switch name {
	case "deadline":
		ctx, cancel := context.WithCancelCause(t.Context())
		t.Cleanup(func() { cancel(context.Canceled) })
		return continuityDeadlineContext{ctx}, func() error { cancel(context.DeadlineExceeded); return context.DeadlineExceeded }
	case "canceled":
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		return ctx, func() error { cancel(); return context.Canceled }
	case "busy":
		return t.Context(), func() error { return renewalCodeError(5) }
	case "locked":
		return t.Context(), func() error { return renewalCodeError(6) }
	default:
		t.Fatalf("unknown failure %q", name)
		return nil, nil
	}
}

func recordContinuityProbe(ctx context.Context, f *fixture, g adhoclease.Grant) (int, error) {
	counter := &authorityWorkspaceCounter{}
	p := f.store.GuardWorkspace(g, counter)
	err := p.RecordWorkspaceRenewal(ctx, &executor.Workspace{}, g.Run.Lease, time.Unix(0, f.clock.Load()))
	return counter.calls, err
}

func continuityExpiry(t *testing.T, f *fixture, g adhoclease.Grant) string {
	t.Helper()
	var expiry string
	if err := f.db.QueryRow("SELECT expires_at FROM adhoc_grants WHERE lease_token=?", g.Run.Lease.Token).Scan(&expiry); err != nil {
		t.Fatal(err)
	}
	return expiry
}

func assertContinuityState(t *testing.T, f *fixture, want string) {
	t.Helper()
	if got := adhoclease.ContinuityStateForTest(f.store); got != want {
		t.Errorf("continuity state=%s, want %s", got, want)
	}
}

func assertNoContinuityExtension(t *testing.T, f *fixture, g adhoclease.Grant, before string) {
	t.Helper()
	if after := continuityExpiry(t, f, g); after != before {
		t.Errorf("unvalidated renewal extended authority: before=%s after=%s", before, after)
	}
}

func assertContinuityHardRenewal(t *testing.T, err error) {
	t.Helper()
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossRenewalUnavailable {
		t.Errorf("want hard quarantine renewal loss, got %v", err)
	}
}

func retainContinuityDivergence(t *testing.T, f *fixture, g adhoclease.Grant) {
	t.Helper()
	var old []byte
	if err := f.db.QueryRow("SELECT head FROM adhoc_continuity WHERE id=1").Scan(&old); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordIntent(t.Context(), g, operation(t, "progress"), adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	var current []byte
	if err := f.db.QueryRow("SELECT head FROM adhoc_continuity WHERE id=1").Scan(&current); err != nil {
		t.Fatal(err)
	}
	if string(old) == string(current) {
		t.Fatal("positive control did not advance continuity head")
	}
	if _, err := f.db.Exec("UPDATE adhoc_continuity SET head=? WHERE id=1", old); err != nil {
		t.Fatal(err)
	}
}

func installContinuityRenewalProbe(t *testing.T, f *fixture, hook func(context.Context, string)) {
	t.Helper()
	db := continuityProbeDB(t, f, func(ctx context.Context, query string) (driver.Rows, error, bool) {
		if strings.HasPrefix(query, "UPDATE adhoc_grants SET expires_at=") {
			hook(ctx, query)
		}
		return nil, nil, false
	})
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	restore := adhoclease.SwapRenewalForTest(f.store, conn)
	t.Cleanup(func() {
		restore()
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
}
