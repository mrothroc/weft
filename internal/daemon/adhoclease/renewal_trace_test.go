package adhoclease_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"
	"testing"

	"modernc.org/sqlite"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

type traceConnector struct {
	path  string
	trace *queryTrace
}
type queryTrace struct {
	mu      sync.Mutex
	queries []string
}

func (t *queryTrace) record(query string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.queries = append(t.queries, strings.ToLower(strings.Join(strings.Fields(query), " ")))
}
func (c traceConnector) Driver() driver.Driver { return &sqlite.Driver{} }
func (c traceConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.path)
	if err != nil {
		return nil, err
	}
	return traceConn{conn, c.trace}, nil
}

type traceConn struct {
	driver.Conn
	trace *queryTrace
}

func (c traceConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.trace.record(query)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
func (c traceConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.trace.record(query)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}
func (c traceConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.trace.record("BEGIN")
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}
func TestRenewalOneConditionalUpdate(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	trace := &queryTrace{}
	db := sql.OpenDB(traceConnector{f.config.Path, trace})
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	restore := adhoclease.SwapRenewalForTest(f.store, conn)
	defer restore()
	if _, err := f.store.Renew(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if len(trace.queries) != 1 || !strings.HasPrefix(trace.queries[0], "update adhoc_grants set expires_at=") || !strings.Contains(trace.queries[0], "returning expires_at") {
		t.Fatalf("healthy renewal statements=%q; want ONE conditional UPDATE RETURNING", trace.queries)
	}
}
