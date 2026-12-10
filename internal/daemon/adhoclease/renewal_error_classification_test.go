package adhoclease_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"
	"time"

	"modernc.org/sqlite"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

type renewalCodeError int

func (e renewalCodeError) Code() int   { return int(e) }
func (renewalCodeError) Error() string { return "opaque driver failure" }

type renewalErrorConnector struct{ err error }

func (c renewalErrorConnector) Driver() driver.Driver { return &sqlite.Driver{} }
func (c renewalErrorConnector) Connect(context.Context) (driver.Conn, error) {
	return renewalErrorConn(c), nil
}

type renewalErrorConn struct{ err error }

func (renewalErrorConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (renewalErrorConn) Close() error              { return nil }
func (renewalErrorConn) Begin() (driver.Tx, error) { return nil, errors.New("unexpected transaction") }
func (c renewalErrorConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, c.err
}

func checkRenewalTransient(t *testing.T, err error, g adhoclease.Grant) *executor.RenewalTransientError {
	t.Helper()
	var attempt *executor.RenewalTransientError
	if !errors.As(err, &attempt) || !executor.IsRenewalTransient(err, g.Binding()) || !attempt.Binding.Equal(g.Binding()) || attempt.Phase != "renewal_update" || errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("renewal attempt became definite loss or invalid transient: %v", err)
	}
	return attempt
}

func TestContinuityFailureWholeTreeClassification(t *testing.T) {
	deadline, stop := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer stop()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	corrupt := error(renewalCodeError(11))
	busy := error(renewalCodeError(5))
	ordinary := errors.New("ordinary close failure")
	integrity := adhoclease.ContinuityIntegrityFailureForTest()
	wrap := func(err error) error { return fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", err)) }
	cases := []struct {
		name           string
		ctx            context.Context
		err            error
		want, category string
	}{
		{"deadline", deadline, context.DeadlineExceeded, "transient", "deadline_exceeded"},
		{"canceled", canceled, context.Canceled, "transient", "context_canceled"},
		{"busy", t.Context(), busy, "transient", "store_busy"},
		{"locked", t.Context(), renewalCodeError(6), "transient", "store_busy"},
		{"extended_busy", t.Context(), renewalCodeError(5 | 2<<8), "transient", "store_busy"},
		{"extended_locked", t.Context(), renewalCodeError(6 | 1<<8), "transient", "store_busy"},
		{"wrapped_busy", t.Context(), wrap(busy), "transient", "store_busy"},
		{"deadline_corrupt", deadline, errors.Join(context.DeadlineExceeded, corrupt), "hard", ""},
		{"corrupt_deadline", deadline, errors.Join(corrupt, context.DeadlineExceeded), "hard", ""},
		{"nested_deadline_corrupt", deadline, wrap(errors.Join(wrap(context.DeadlineExceeded), wrap(corrupt))), "hard", ""},
		{"busy_corrupt", t.Context(), errors.Join(busy, corrupt), "hard", ""},
		{"corrupt_busy", t.Context(), errors.Join(corrupt, busy), "hard", ""},
		{"canceled_ordinary", canceled, errors.Join(context.Canceled, ordinary), "hard", ""},
		{"ordinary_canceled", canceled, errors.Join(ordinary, context.Canceled), "hard", ""},
		{"integrity_canceled", canceled, errors.Join(integrity, context.Canceled), "hard", ""},
		{"canceled_integrity", canceled, errors.Join(context.Canceled, integrity), "hard", ""},
		{"missing_deadline", deadline, errors.Join(sql.ErrNoRows, context.DeadlineExceeded), "missing", ""},
		{"deadline_missing", deadline, errors.Join(context.DeadlineExceeded, sql.ErrNoRows), "missing", ""},
		{"missing_corrupt", t.Context(), wrap(errors.Join(corrupt, sql.ErrNoRows)), "missing", ""},
		{"internal_deadline", t.Context(), context.DeadlineExceeded, "hard", ""},
		{"internal_cancel", t.Context(), context.Canceled, "hard", ""},
		{"internal_deadline_after_outer_expiry", deadline, adhoclease.CaptureContinuityFailureForTest(t.Context(), context.DeadlineExceeded), "hard", ""},
		{"captured_caller_deadline", t.Context(), adhoclease.CaptureContinuityFailureForTest(deadline, context.DeadlineExceeded), "transient", "deadline_exceeded"},
		{"unrelated_after_cancel", canceled, ordinary, "hard", ""},
		{"lookalike", t.Context(), errors.New("SQLITE_BUSY context deadline exceeded"), "hard", ""},
		{"all_transient", deadline, errors.Join(wrap(busy), context.DeadlineExceeded), "transient", "deadline_exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, category := adhoclease.ClassifyContinuityFailureForTest(tc.ctx, tc.err)
			if kind != tc.want || category != tc.category {
				t.Errorf("classification=%s/%s, want %s/%s", kind, category, tc.want, tc.category)
			}
		})
	}
}

type countedContinuityCause struct {
	visits *int
	cause  error
}

func (countedContinuityCause) Error() string   { return "counted cause" }
func (e countedContinuityCause) Unwrap() error { *e.visits++; return e.cause }

// This is an external work/allocation ceiling, not the implementation's own
// reported counter. Construction occurs outside AllocsPerRun. Traversing every
// child (or building an input-sized work list) is not needed to fail closed.
func TestContinuityFailureTraversalBound(t *testing.T) {
	const budget = 256
	for _, shape := range []string{"deep", "wide"} {
		t.Run(shape, func(t *testing.T) {
			visits := 0
			var tree error = renewalCodeError(5)
			if shape == "deep" {
				for range budget * 16 {
					tree = countedContinuityCause{&visits, tree}
				}
			} else {
				children := make([]error, budget*16)
				for i := range children {
					children[i] = countedContinuityCause{&visits, renewalCodeError(5)}
				}
				tree = errors.Join(children...)
			}
			var kind string
			allocs := testing.AllocsPerRun(5, func() {
				visits = 0
				kind, _ = adhoclease.ClassifyContinuityFailureForTest(t.Context(), tree)
			})
			if visits > budget {
				t.Errorf("unbounded error-tree traversal: visits=%d ceiling=%d", visits, budget)
			}
			if kind != "hard" {
				t.Errorf("exhausted traversal established %q instead of HARD", kind)
			}
			if allocs > budget+16 {
				t.Errorf("error-tree allocation ceiling exceeded: %g", allocs)
			}
		})
	}
}

func TestRenewalContentionClassifiedTransient(t *testing.T) {
	for _, code := range []int{5, 6, 5 | 1<<8, 5 | 2<<8, 6 | 1<<8} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			cause := fmt.Errorf("wrapped: %w", renewalCodeError(code))
			db := sql.OpenDB(renewalErrorConnector{cause})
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
			_, err = f.store.Renew(t.Context(), g)
			attempt := checkRenewalTransient(t, err, g)
			if attempt.Category != "store_busy" || !errors.Is(attempt, cause) {
				t.Fatal("driver cause discarded")
			}
		})
	}
}

func TestRenewalContextFailureClassifiedTransient(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "cancellation"
		if deadline {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			ctx, cancel := context.WithCancel(t.Context())
			if deadline {
				cancel()
				ctx, cancel = context.WithDeadline(t.Context(), time.Unix(0, 0))
			}
			cancel()
			_, err := f.store.Renew(ctx, g)
			attempt := checkRenewalTransient(t, err, g)
			category := "context_canceled"
			if deadline {
				category = "deadline_exceeded"
			}
			if attempt.Category != category || !errors.Is(attempt, ctx.Err()) {
				t.Fatalf("request cancellation lost deadline classification/cause: %v", attempt)
			}
		})
	}
}

func TestRenewalNoRowsRemainsDefiniteRefusal(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	if _, err := f.db.ExecContext(t.Context(), "UPDATE adhoc_grants SET state='revoked' WHERE lease_token=?", g.Run.Lease.Token); err != nil {
		t.Fatal(err)
	}
	_, err := f.store.Renew(t.Context(), g)
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossRenewalRefused || !errors.Is(err, sql.ErrNoRows) || executor.IsRenewalTransient(err, g.Binding()) {
		t.Fatalf("no-row refusal gained retry permission: %v", err)
	}
}

func TestRenewalUnexpectedFailureRemainsUnavailable(t *testing.T) {
	for _, cause := range []error{renewalCodeError(11), errors.New("SQLITE_BUSY database is locked")} {
		f := newFixture(t)
		g := f.grant(t)
		db := sql.OpenDB(renewalErrorConnector{cause})
		conn, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		restore := adhoclease.SwapRenewalForTest(f.store, conn)
		_, err = f.store.Renew(t.Context(), g)
		restore()
		if err := errors.Join(conn.Close(), db.Close()); err != nil {
			t.Fatal(err)
		}
		var lost *executor.LeaseLostError
		if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossRenewalUnavailable || !errors.Is(err, cause) {
			t.Fatalf("unexpected error gained retry permission: %v", err)
		}
	}
}
