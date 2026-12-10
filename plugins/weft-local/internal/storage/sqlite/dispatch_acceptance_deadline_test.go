package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Like the queue's injected clock, this models expiry without racing the SQL
// driver's asynchronous context cancellation against the pre-commit guard.
type acceptanceDeadlineContext struct {
	context.Context
	deadline atomic.Int64
}

func (c *acceptanceDeadlineContext) Deadline() (time.Time, bool) {
	return time.Unix(0, c.deadline.Load()), true
}

func acceptanceDeadlineTrace(t *testing.T, s *SQLiteStore) *RenewalSQLTrace {
	t.Helper()
	var sequence int
	var name, path string
	if err := s.db.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	original := s.db
	trace := &RenewalSQLTrace{}
	db := sql.OpenDB(renewalTraceConnector{native: original.Driver(), path: path, trace: trace})
	db.SetMaxOpenConns(1)
	s.db = db
	t.Cleanup(func() {
		s.db = original
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return trace
}

func TestDispatchAcceptanceDeadlineRollsBackEverything(t *testing.T) {
	for _, stage := range []string{"insert into task_queue(", "insert into dispatch_lifecycle_receipts", "update dispatch_lifecycle_handles set phase='accepted'"} {
		t.Run(stage, func(t *testing.T) {
			s, p, _, raw, payload := acceptanceFixture(t)
			trace := acceptanceDeadlineTrace(t, s)
			ctx := &acceptanceDeadlineContext{Context: t.Context()}
			ctx.deadline.Store(time.Now().Add(time.Hour).UnixNano())
			reached := false
			trace.Reset(func(_ context.Context, query string) error {
				if strings.HasPrefix(query, stage) {
					reached = true
					ctx.deadline.Store(time.Now().Add(-time.Hour).UnixNano())
				}
				return nil
			})
			_, err := s.AcceptDispatch(ctx, raw, payload)
			if !reached {
				t.Fatal("expiry injection not reached")
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("late acceptance error=%v want DeadlineExceeded", err)
			}
			requireAdmissionRows(t, s.db, 0)
			var count int
			if err := s.db.QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts").Scan(&count); err != nil || count != 0 {
				t.Fatalf("receipt escaped rollback: count=%d err=%v", count, err)
			}
			var state, phase string
			if err := s.db.QueryRow("SELECT state FROM dispatch_session_reservations WHERE preparation_id=?", p.Binding.PreparationID).Scan(&state); err != nil || state != "bound" {
				t.Fatalf("transfer escaped rollback: state=%s err=%v", state, err)
			}
			if err := s.db.QueryRow("SELECT phase FROM dispatch_lifecycle_handles").Scan(&phase); err != nil || phase != "open" {
				t.Fatalf("accepted phase escaped rollback: phase=%s err=%v", phase, err)
			}
		})
	}
}

func TestDispatchAcceptanceDeadlineRetainedReceiptReplay(t *testing.T) {
	s, _, _, raw, payload := acceptanceFixture(t)
	first, err := s.AcceptDispatch(t.Context(), raw, payload)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &acceptanceDeadlineContext{Context: t.Context()}
	ctx.deadline.Store(time.Now().Add(-time.Hour).UnixNano())
	replay, err := s.AcceptDispatch(ctx, raw, payload)
	if err != nil {
		t.Fatalf("retained receipt refused by insert deadline: %v", err)
	}
	want, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(replay)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatal("receipt replay changed acceptance")
	}
	requireAdmissionRows(t, s.db, 1)
}
