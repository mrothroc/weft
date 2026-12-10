package adhoclease_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"modernc.org/sqlite"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

type renewalWriterConnector struct {
	path    string
	locked  chan struct{}
	release chan struct{}
	samples chan time.Duration
}

func (c *renewalWriterConnector) Driver() driver.Driver { return &sqlite.Driver{} }
func (c *renewalWriterConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.path)
	if err != nil {
		return nil, err
	}
	return &renewalWriterConn{Conn: conn, owner: c}, nil
}

type renewalWriterConn struct {
	driver.Conn
	owner *renewalWriterConnector
	start time.Time
}

func (c *renewalWriterConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
func (c *renewalWriterConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	if err == nil && query == "BEGIN IMMEDIATE" {
		c.start = time.Now()
		if c.owner.locked != nil {
			close(c.owner.locked)
			<-c.owner.release
			c.owner.locked = nil
		}
	}
	if err == nil && query == "COMMIT" {
		c.owner.samples <- time.Since(c.start)
	}
	return result, err
}

func TestRenewalWriterLockHoldMeasurement(t *testing.T) {
	f := newFixture(t)
	f.request.Cadence, f.request.TTL = 100*time.Millisecond, 2*time.Second
	g := f.grant(t)
	probe := &renewalWriterConnector{path: f.config.Path + "?mode=rw&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)", locked: make(chan struct{}), release: make(chan struct{}), samples: make(chan time.Duration, 32)}
	locked := probe.locked
	db := sql.OpenDB(probe)
	db.SetMaxOpenConns(1)
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	restore := adhoclease.SwapCheckpointWriterForTest(f.store, db)
	defer restore()
	op := operation(t, "progress")
	done := make(chan error, 1)
	go func() { done <- f.store.RecordIntent(t.Context(), g, op, adhoclease.Active) }()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		t.Fatal("writer lock not acquired")
	}
	_, busy := f.store.Renew(t.Context(), g)
	close(probe.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var coded interface{ Code() int }
	if !errors.As(busy, &coded) || coded.Code()&255 != 5 || !executor.IsRenewalTransient(busy, g.Binding()) {
		t.Fatalf("writer did not contend with renewal: %v", busy)
	}
	if _, err := f.store.Renew(t.Context(), g); err != nil {
		t.Fatalf("renewal refused after writer committed: %v", err)
	}
	for range 20 {
		if err := f.store.RecordIntent(t.Context(), g, operation(t, "progress"), adhoclease.Active); err != nil {
			t.Fatal(err)
		}
	}
	// requestRenewal's three backoffs for this registered cadence.
	var window time.Duration
	for retry := range 3 {
		window += min((10*time.Millisecond)<<retry, g.Cadence/4)
	}
	var longest time.Duration
	for range 21 {
		longest = max(longest, <-probe.samples)
	}
	t.Logf("real RecordIntent writer BEGIN IMMEDIATE-to-COMMIT: samples=21 max=%s; existing renewal retry backoffs=%s at cadence=%s", longest, window, g.Cadence)
	if longest <= 0 {
		t.Fatal("writer hold measurement absent")
	}
}
