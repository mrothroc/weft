package escalation

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"modernc.org/sqlite"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
)

func closeInboxFixture(t *testing.T, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Error(err)
	}
}

func TestInboxOwnerLatch(t *testing.T) {
	changed := false
	reader := NewPendingReader(pendingRows(func(context.Context) ([]*Escalation, error) { changed = true; return nil, errors.New("read failed") }), nil, func(string) error {
		if changed {
			return inboxRestart{}
		}
		return nil
	})
	_, err := reader.Read(t.Context())
	var restart inboxRestart
	if !errors.As(err, &restart) {
		t.Fatalf("owner change masked by %v", err)
	}
}

func TestInboxWriterAcquisition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, s)
	row, err := s.CreateEscalation(t.Context(), &Escalation{TaskID: "t", Question: "choice"})
	if err != nil {
		t.Fatal(err)
	}
	block, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, block)
	if _, err = block.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := block.Exec("ROLLBACK"); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	_, err = s.ResolveEscalationAndAcknowledge(ctx, row.ID, "A", "actor", func(context.Context, *sql.Tx) error { t.Fatal("unexpected ack"); return nil })
	if err == nil || ctx.Err() != nil {
		t.Fatalf("late CAS: %v, parent %v", err, ctx.Err())
	}
	var busy *DecisionInboxBusyError
	if !errors.As(err, &busy) || busy.Store != InboxStore || busy.RemainingBudgetMS < 0 || busy.RemainingBudgetMS > 400 {
		t.Fatalf("CAS refusal: %v", err)
	}
	create, stopCreate := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer stopCreate()
	if _, err = s.CreateEscalation(create, &Escalation{TaskID: "t"}); !errors.As(err, &busy) {
		t.Fatalf("create: %v", err)
	}
	read, stopRead := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer stopRead()
	if rows, err := s.ListPendingEscalations(read); err != nil || len(rows) != 1 {
		t.Fatalf("warm WAL read: %v %v", rows, err)
	}
	sqliteguardtest.RequirePragmas(t, s.db, map[string]int{"busy_timeout": 5000})
}

func TestInboxRetryCutoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		parent, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		ctx, cancel := WithInboxBudget(parent)
		defer cancel()
		lazy := NewLazyStore("unused")
		lazy.mu.Lock()
		defer lazy.mu.Unlock()
		var busy *DecisionInboxBusyError
		if err := AcquireInboxLock(ctx, &lazy.mu); !errors.As(err, &busy) || busy.RemainingBudgetMS != 0 || time.Since(start) != 900*time.Millisecond || parent.Err() != nil {
			t.Fatalf("gate cutoff %v after %v", err, time.Since(start))
		}
		if err := InboxAcquisitionError(ctx, InboxStore, ctx.Err(), false); errors.As(err, &busy) {
			t.Fatalf("uncontended expiry: %v", err)
		}
	})
}

func TestInboxAcquisitionDeadlineEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := WithInboxBudget(t.Context())
		defer cancel()
		<-ctx.Done()
		expired, stop := context.WithTimeout(t.Context(), -time.Second)
		defer stop()
		past, done := WithInboxBudget(expired)
		defer done()
		ordinary := errors.New("query failed")
		for _, tc := range []struct {
			label        string
			ctx          context.Context
			err          error
			waited, busy bool
		}{
			{"contended cutoff", ctx, context.DeadlineExceeded, true, true},
			{"uncontended cutoff", ctx, context.DeadlineExceeded, false, false},
			{"detached without cutoff cause", context.WithoutCancel(ctx), context.DeadlineExceeded, true, false},
			{"unrelated error after wait", ctx, ordinary, true, false},
			{"expired on entry", past, context.DeadlineExceeded, false, true},
			{"unrelated error on entry", past, ordinary, false, false},
		} {
			got := InboxAcquisitionError(tc.ctx, InboxStore, tc.err, tc.waited)
			var busy *DecisionInboxBusyError
			if errors.As(got, &busy) != tc.busy || !errors.Is(got, tc.err) {
				t.Errorf("%s: got %v, want busy=%t and cause %v", tc.label, got, tc.busy, tc.err)
			}
		}
	})
}

func TestInboxMonotonicBudget(t *testing.T) {
	for input, want := range map[time.Duration]time.Duration{
		100 * time.Millisecond: 75 * time.Millisecond, time.Second: 900 * time.Millisecond, 5 * time.Second: 2 * time.Second,
	} {
		if got := inboxAllowance(input); got != want {
			t.Fatalf("allowance for %v = %v", input, got)
		}
	}
	ctx, cancel := WithInboxBudget(t.Context())
	defer cancel()
	d, _ := InboxBudgetCutoff(ctx)
	// Round(0) strips only the monotonic reading. Equal checks the instant,
	// so also require a difference in the stored representation.
	wall := d.Round(0)
	if !d.Equal(wall) || reflect.DeepEqual(d, wall) || time.Until(d) > InboxBudgetLimit {
		t.Fatalf("cutoff lacks monotonic baseline or exceeds cap: %v", d)
	}
	nested, done := WithInboxBudget(context.WithoutCancel(ctx))
	defer done()
	if got, ok := InboxBudgetCutoff(nested); !ok || got != d {
		t.Fatalf("cutoff reset on detach: %v -> %v", d, got)
	}
	for _, past := range []time.Time{time.Now().Add(-time.Second), time.Unix(0, 0)} {
		expired, stop := context.WithDeadline(t.Context(), past)
		path := filepath.Join(t.TempDir(), "missing", "daemon.db")
		_, err := OpenInbox(expired, path, true)
		stop()
		var busy *DecisionInboxBusyError
		if !errors.As(err, &busy) || busy.RemainingBudgetMS != 0 || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("past deadline reached opener or lost zero budget: %v", err)
		}
	}
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	_, err := OpenInbox(cancelled, ":memory:", true)
	var busy *DecisionInboxBusyError
	if !errors.Is(err, context.Canceled) || errors.As(err, &busy) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestInboxAcquisition(t *testing.T) {
	lazy := NewLazyStore(filepath.Join(t.TempDir(), "daemon.db"))
	lazy.mu.Lock()
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	_, err := lazy.ListPendingEscalations(ctx)
	lazy.mu.Unlock()
	cancel()
	var busy *DecisionInboxBusyError
	if !errors.As(err, &busy) || lazy.OpenCount() != 0 {
		t.Fatalf("gate: %v", err)
	}
	s, err := OpenInbox(t.Context(), lazy.dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, s)
	sqliteguardtest.ReplacePooledConnection(t, s.db)
	sqliteguardtest.RequirePragmas(t, s.db, map[string]int{"busy_timeout": 0, "foreign_keys": 1})
	pin, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 120*time.Millisecond)
	_, err = s.CountPendingEscalations(ctx)
	cancel()
	if err := pin.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.As(err, &busy) {
		t.Fatalf("pin: %v", err)
	}
	if _, err = lazy.ListPendingEscalations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = lazy.Close(); err != nil {
		t.Fatal(err)
	}
}

// Inject a real native lock failure at the owner query alone. The first
// schema probes and the writer reservation must succeed in both cases.
type inboxOwnerFault struct {
	path       string
	fault      error
	beforeExec func(string) error
	afterBegin func(error)
}

func (f *inboxOwnerFault) Driver() driver.Driver { return &sqlite.Driver{} }
func (f *inboxOwnerFault) Connect(context.Context) (driver.Conn, error) {
	c, err := f.Driver().Open(f.path)
	if err != nil {
		return nil, err
	}
	return &inboxOwnerConn{c, c.(driver.ExecerContext), f}, nil
}

type inboxOwnerConn struct {
	driver.Conn
	driver.ExecerContext
	f *inboxOwnerFault
}

func (c *inboxOwnerConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.f.beforeExec != nil {
		if err := c.f.beforeExec(query); err != nil {
			return nil, err
		}
	}
	res, err := c.ExecerContext.ExecContext(ctx, query, args)
	if query == "BEGIN IMMEDIATE" && c.f.afterBegin != nil {
		c.f.afterBegin(err)
	}
	return res, err
}

func (c *inboxOwnerConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "FROM escalation_owner_control WHERE singleton") && c.f.fault != nil {
		return nil, c.f.fault
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func TestInboxOwnerContention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, s)
	f := &inboxOwnerFault{path: path}
	db := sql.OpenDB(f)
	defer closeInboxFixture(t, db)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}()
	if _, err = tx.Exec("UPDATE decision_inbox SET question=question"); err != nil {
		t.Fatal(err)
	}
	_, f.fault = db.Exec("BEGIN IMMEDIATE")
	if !sqliteguard.IsContention(f.fault) {
		t.Fatal(f.fault)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, probe := range []func(context.Context, *sql.DB) error{checkOwnerOpen, initializeOwnerSchema} {
		if err = probe(t.Context(), db); !sqliteguard.IsContention(err) {
			t.Fatalf("lost native owner evidence: %v", err)
		}
	}
	f.fault = nil
	if err = checkOwnerOpen(t.Context(), db); err != nil {
		t.Fatal(err)
	}
}

func TestInboxCreateWriterDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, s)
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInboxFixture(t, holder)
	holder.SetMaxOpenConns(1)
	if _, err = holder.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	active := true
	defer func() {
		if active {
			if _, err := holder.Exec("ROLLBACK"); err != nil {
				t.Error(err)
			}
		}
	}()

	parent, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	deadline, _ := parent.Deadline()
	want := &Escalation{TaskID: "t", Question: "choice"}
	row, err := s.CreateEscalation(parent, want)
	returned := time.Now()
	var busy *DecisionInboxBusyError
	if row != nil || !errors.As(err, &busy) || busy.Store != InboxStore || busy.RemainingBudgetMS != 0 || !sqliteguard.IsContention(err) || !errors.Is(err, context.DeadlineExceeded) || !returned.Before(deadline) {
		t.Fatalf("create returned row=%v err=%v with %v left on parent", row, err, deadline.Sub(returned))
	}
	sqliteguardtest.RequirePragmas(t, s.db, map[string]int{"busy_timeout": 5000})
	if n, err := s.CountPendingEscalations(t.Context()); err != nil || n != 0 {
		t.Fatalf("failed acquisition left %d rows: %v", n, err)
	}
	if _, err = holder.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	active = false
	row, err = s.CreateEscalation(t.Context(), want)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListAllEscalations(t.Context())
	if err != nil || len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("after release: %v %v", rows, err)
	}
	sqliteguardtest.RequirePragmas(t, s.db, map[string]int{"busy_timeout": 5000})
}

func TestInboxCreateWriterAttempts(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		begins, inserts, commits int
	}{
		{"release", 2, 1, 1},
		{"cancel", 1, 0, 0},
		{"maintenance", 2, 0, 0},
		{"insert failure", 2, 1, 0},
		{"commit failure", 2, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			holder, err := NewStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer closeInboxFixture(t, holder)
			if _, err = holder.db.Exec("BEGIN IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
			active := true
			defer func() {
				if active {
					if _, err := holder.db.Exec("ROLLBACK"); err != nil {
						t.Error(err)
					}
				}
			}()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var begins, inserts, commits int
			var nativeBusy error
			probe := &inboxOwnerFault{path: path}
			// The first failed BEGIN is the barrier. Change ownership or release
			// the competing writer before the next attempt, without timing a sleep.
			probe.afterBegin = func(err error) {
				begins++
				if begins != 1 {
					return
				}
				if !sqliteguard.IsContention(err) {
					t.Fatalf("first reservation: %v", err)
				}
				nativeBusy = err
				switch tc.name {
				case "cancel":
					cancel()
				case "maintenance":
					if _, e := holder.db.Exec("UPDATE escalation_owner_control SET phase='maintenance'"); e != nil {
						t.Fatal(e)
					}
				}
				if _, e := holder.db.Exec("COMMIT"); e != nil {
					t.Fatal(e)
				}
				active = false
			}
			probe.beforeExec = func(q string) error {
				switch {
				case strings.HasPrefix(q, "INSERT INTO decision_inbox"):
					inserts++
					if tc.name == "insert failure" {
						return nativeBusy
					}
				case q == "COMMIT":
					commits++
					if tc.name == "commit failure" {
						return nativeBusy
					}
				}
				return nil
			}
			s := &Store{db: sql.OpenDB(probe)}
			defer closeInboxFixture(t, s)
			s.db.SetMaxOpenConns(1)
			row, err := s.CreateEscalation(ctx, &Escalation{TaskID: "t", Question: "question"})
			if begins != tc.begins || inserts != tc.inserts || commits != tc.commits {
				t.Fatalf("begins=%d inserts=%d commits=%d err=%v", begins, inserts, commits, err)
			}
			var busy *DecisionInboxBusyError
			var maintenance *sqliteguard.MaintenanceError
			if errors.As(err, &busy) {
				t.Fatalf("post-reservation result misclassified: %v", err)
			}
			switch tc.name {
			case "release":
				if err != nil || row == nil {
					t.Fatalf("create: %v %v", row, err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation: %v", err)
				}
			case "maintenance":
				if !errors.As(err, &maintenance) {
					t.Fatalf("changed owner: %v", err)
				}
			default:
				if !errors.Is(err, nativeBusy) {
					t.Fatalf("lost injected cause: %v", err)
				}
			}
			if tc.name != "release" {
				if row != nil {
					t.Fatal("returned uncommitted row")
				}
				var n int
				if err := s.db.QueryRow("SELECT count(*) FROM decision_inbox").Scan(&n); err != nil || n != 0 {
					t.Fatalf("rows=%d err=%v", n, err)
				}
			}
		})
	}
}
