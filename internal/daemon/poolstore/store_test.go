package poolstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

var testTime = time.Date(2026, 12, 4, 12, 0, 0, 100_000_000, time.UTC)

func openPool(t *testing.T, root string, now func() time.Time) *Store {
	t.Helper()
	s, err := Open(t.Context(), root, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func enqueueInput(id string) EnqueueRequest {
	return EnqueueRequest{
		RunID: id, AdmissionKey: "occurrence/" + id, AdmissionDigest: "digest/" + id,
		DispatchedAt: testTime, Target: "local", PredecessorRunID: "previous", TaskRef: "subject",
		Request: []byte{1, 2, 3}, Priority: 7,
	}
}

func TestEnqueue(t *testing.T) {
	root := projectRoot(t)
	now := testTime.Add(time.Second)
	s := openPool(t, root, func() time.Time { return now })
	req := enqueueInput("run-1")
	got, err := s.Enqueue(t.Context(), req)
	want := Run{EnqueueRequest: req, RowKey: req.RunID, Placement: "pool", Status: "pending", CreatedAt: timefmt.Format(now)}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Enqueue = %+v, %v; want persisted pending run %+v", got, err, want)
	}
	other := openPool(t, root, func() time.Time { return now })
	read, err := other.GetRun(t.Context(), got.RowKey)
	if err != nil || !reflect.DeepEqual(read, want) {
		t.Fatalf("GetRun from another handle = %+v, %v; want %+v", read, err, want)
	}
	if _, err := other.GetRun(t.Context(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetRun missing = %v, want ErrNotFound", err)
	}
}

func TestEnqueueDedup(t *testing.T) {
	root := projectRoot(t)
	first := openPool(t, root, nil)
	second := openPool(t, root, nil)
	req := enqueueInput("dedup-run")
	retry := req
	retry.RunID = "another-candidate"
	type result struct {
		run Run
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for store, req := range map[*Store]EnqueueRequest{first: req, second: retry} {
		go func() {
			<-start
			run, err := store.Enqueue(t.Context(), req)
			results <- result{run, err}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.run.AdmissionKey != req.AdmissionKey || !reflect.DeepEqual(a.run, b.run) {
		t.Fatalf("concurrent occurrence replay should return the same run: %+v and %+v", a, b)
	}

	retry.AdmissionDigest = "changed"
	if _, err := second.Enqueue(t.Context(), retry); !errors.Is(err, ErrConflict) {
		t.Errorf("changed admission digest = %v, want ErrConflict", err)
	}
	collision := enqueueInput(a.run.RunID)
	collision.AdmissionKey = "different-occurrence"
	if _, err := second.Enqueue(t.Context(), collision); !errors.Is(err, ErrConflict) {
		t.Errorf("run ID reused for a different occurrence = %v, want ErrConflict", err)
	}
	var count int
	if err := second.db.QueryRow("SELECT count(*) FROM pool_runs").Scan(&count); err != nil || count != 1 {
		t.Fatalf("deduplicated run count = %d, want 1: %v", count, err)
	}
}

func enqueueRun(t *testing.T, s *Store, id string) Run {
	t.Helper()
	run, err := s.Enqueue(t.Context(), enqueueInput(id))
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func acquireInput(id, who string) AcquireRequest {
	return AcquireRequest{RunID: id, WorkerID: "worker-" + who, SessionInstance: "session-" + who,
		OperationKey: "acquire-" + who, TTL: time.Second}
}

func TestAcquire(t *testing.T) {
	s := openPool(t, projectRoot(t), func() time.Time { return testTime })
	run := enqueueRun(t, s, "acquire-run")
	req := acquireInput(run.RunID, "one")
	got, err := s.Acquire(t.Context(), req)
	if err != nil || got.RunID != req.RunID || got.Attempt != 1 || got.Generation != 1 ||
		got.LeaseToken == "" || got.WorkerID != req.WorkerID || got.SessionInstance != req.SessionInstance ||
		got.LeasedAt != timefmt.Format(testTime) || got.ExpiresAt != timefmt.Format(testTime.Add(req.TTL)) || got.RetiredAt != "" {
		t.Fatalf("Acquire should return the first current grant, got %+v: %v", got, err)
	}
	if stored, err := s.GetGrant(t.Context(), run.RunID, 1); err != nil || stored != got {
		t.Errorf("GetGrant = %+v, %v; want %+v", stored, err, got)
	}
	if stored, err := s.GetRun(t.Context(), run.RowKey); err != nil || stored.Status != "leased" {
		t.Errorf("run state after grant = %q, %v; want leased", stored.Status, err)
	}
	if replay, err := s.Acquire(t.Context(), req); err != nil || replay != got {
		t.Errorf("Acquire replay = %+v, %v; want %+v", replay, err, got)
	}
	req.TTL *= 2
	if _, err := s.Acquire(t.Context(), req); !errors.Is(err, ErrConflict) {
		t.Errorf("changed acquire request = %v, want ErrConflict", err)
	}
	if _, err := s.Acquire(t.Context(), acquireInput(run.RunID, "another")); !errors.Is(err, ErrUnavailable) {
		t.Errorf("second worker acquire = %v, want ErrUnavailable", err)
	}
}

func TestAcquireContention(t *testing.T) {
	root := projectRoot(t)
	now := func() time.Time { return testTime }
	first, second := openPool(t, root, now), openPool(t, root, now)
	for trial := range 50 {
		id := fmt.Sprintf("race-%d", trial)
		enqueueRun(t, first, id)
		start := make(chan struct{})
		results := make(chan error, 2)
		for store, worker := range map[*Store]string{first: "one", second: "two"} {
			go func() {
				<-start
				_, err := store.Acquire(t.Context(), acquireInput(id, worker))
				results <- err
			}()
		}
		close(start)
		winners := 0
		for range cap(results) {
			err := <-results
			switch {
			case err == nil:
				winners++
			case !errors.Is(err, ErrUnavailable):
				t.Errorf("race %d unexpected loser error: %v", trial, err)
			}
		}
		var current int
		if err := second.db.QueryRow("SELECT count(*) FROM pool_grants WHERE run_id=? AND retired_at IS NULL", id).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if winners != 1 || current != 1 {
			t.Fatalf("race %d: winners=%d current grants=%d, want one each", trial, winners, current)
		}
	}
}

func acquireGrant(t *testing.T, s *Store, req AcquireRequest) Grant {
	t.Helper()
	grant, err := s.Acquire(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

// The boundary pair is .100000000Z / .100000001Z. The trimmed spelling of
// the first instant would sort after the second, so a ragged encoding cannot
// accidentally pass the live check.
func assertStoredBoundary(t *testing.T, s *Store, g Grant, expiry time.Time) {
	t.Helper()
	before := timefmt.Format(expiry.Add(-time.Nanosecond))
	at := timefmt.Format(expiry)
	var stored string
	var expiredBefore, expiredAt bool
	err := s.db.QueryRow(`SELECT expires_at,expires_at<=?,expires_at<=?
		FROM pool_grants WHERE run_id=? AND generation=?`,
		before, at, g.RunID, g.Generation).Scan(&stored, &expiredBefore, &expiredAt)
	if err != nil || stored != at || expiredBefore || !expiredAt {
		t.Fatalf("stored expiry %q compared to %q / %q: expired=%v / %v, err=%v",
			stored, before, at, expiredBefore, expiredAt, err)
	}
}

func TestRenew(t *testing.T) {
	t.Run("one nanosecond before expiry", func(t *testing.T) {
		now := testTime
		s := openPool(t, projectRoot(t), func() time.Time { return now })
		run := enqueueRun(t, s, "renew-run")
		acquire := acquireInput(run.RunID, "one")
		acquire.TTL = time.Nanosecond
		g := acquireGrant(t, s, acquire)
		expiry := testTime.Add(time.Nanosecond)
		assertStoredBoundary(t, s, g, expiry)

		req := RenewRequest{GrantIdentity: g.GrantIdentity, OperationKey: "renew-1", TTL: time.Second}
		now = expiry.Add(-time.Nanosecond)
		renewed, err := s.Renew(t.Context(), req)
		want := Renewal{GrantIdentity: g.GrantIdentity, RenewedAt: timefmt.Format(now), ExpiresAt: timefmt.Format(now.Add(req.TTL))}
		if err != nil || renewed != want {
			t.Fatalf("renew one nanosecond before stored expiry = %+v, %v; want %+v", renewed, err, want)
		}
		now = now.Add(time.Millisecond)
		if replay, err := s.Renew(t.Context(), req); err != nil || replay != want {
			t.Errorf("renew replay should retain original expiry: %+v, %v", replay, err)
		}
		req.TTL *= 2
		if _, err := s.Renew(t.Context(), req); !errors.Is(err, ErrConflict) {
			t.Errorf("changed renew request = %v, want ErrConflict", err)
		}
		if got, err := s.GetGrant(t.Context(), g.RunID, g.Generation); err != nil || got.ExpiresAt != want.ExpiresAt {
			t.Errorf("stored expiry after replay = %q, %v; want %q", got.ExpiresAt, err, want.ExpiresAt)
		}
	})
	t.Run("at expiry", func(t *testing.T) {
		now := testTime
		s := openPool(t, projectRoot(t), func() time.Time { return now })
		run := enqueueRun(t, s, "expired-renew")
		acquire := acquireInput(run.RunID, "one")
		acquire.TTL = time.Nanosecond
		g := acquireGrant(t, s, acquire)
		now = now.Add(time.Nanosecond)
		assertStoredBoundary(t, s, g, now)
		if _, err := s.Renew(t.Context(), RenewRequest{GrantIdentity: g.GrantIdentity, OperationKey: "renew-at-expiry", TTL: time.Second}); !errors.Is(err, ErrExpired) {
			t.Fatalf("renew at stored expiry = %v, want ErrExpired", err)
		}
		if got, err := s.GetGrant(t.Context(), g.RunID, g.Generation); err != nil || got != g {
			t.Errorf("expired renewal modified the grant: %+v, %v", got, err)
		}
	})
	t.Run("writer deadline", func(t *testing.T) {
		root := projectRoot(t)
		s := openPool(t, root, func() time.Time { return testTime })
		other := openPool(t, root, func() time.Time { return testTime })
		run := enqueueRun(t, s, "busy-renew")
		g := acquireGrant(t, s, acquireInput(run.RunID, "one"))
		writer, err := other.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writer.Close() }()
		if _, err := writer.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = writer.ExecContext(t.Context(), "ROLLBACK") }()
		ctx, cancel := context.WithTimeout(t.Context(), 75*time.Millisecond)
		defer cancel()
		req := RenewRequest{GrantIdentity: g.GrantIdentity, OperationKey: "busy-renewal", TTL: time.Minute}
		if _, err := s.Renew(ctx, req); !errors.Is(err, ErrBusy) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("renew with locked writer and deadline = %v, want ErrBusy and DeadlineExceeded", err)
		}
		if got, err := s.GetGrant(t.Context(), g.RunID, g.Generation); err != nil || got != g {
			t.Errorf("contended renewal modified the grant: %+v, %v", got, err)
		}
	})
}

func TestExpiryReacquire(t *testing.T) {
	now := testTime
	s := openPool(t, projectRoot(t), func() time.Time { return now })
	run := enqueueRun(t, s, "reacquire-run")
	first := acquireInput(run.RunID, "one")
	first.TTL = time.Nanosecond
	g := acquireGrant(t, s, first)
	expiry := now.Add(first.TTL)
	assertStoredBoundary(t, s, g, expiry)
	second := acquireInput(run.RunID, "two")
	now = expiry.Add(-time.Nanosecond)
	if _, err := s.Acquire(t.Context(), second); !errors.Is(err, ErrUnavailable) {
		t.Errorf("reacquire one nanosecond before stored expiry = %v, want ErrUnavailable", err)
	}
	now = expiry
	if _, err := s.Acquire(t.Context(), first); !errors.Is(err, ErrExpired) {
		t.Errorf("original acquire replay at expiry = %v, want ErrExpired", err)
	}
	next, err := s.Acquire(t.Context(), second)
	if err != nil || next.Attempt != g.Attempt+1 || next.Generation != g.Generation+1 ||
		next.LeaseToken == g.LeaseToken || next.LeaseToken == "" || next.LeasedAt != timefmt.Format(expiry) {
		t.Fatalf("reacquire at stored expiry = %+v, %v; want advanced attempt and generation with a fresh token", next, err)
	}
	if previous, err := s.GetGrant(t.Context(), g.RunID, g.Generation); err != nil || previous.RetiredAt != timefmt.Format(expiry) {
		t.Errorf("old generation must be retired at the boundary: %+v, %v", previous, err)
	}
	if _, err := s.Renew(t.Context(), RenewRequest{GrantIdentity: g.GrantIdentity, OperationKey: "stale-renew", TTL: time.Second}); !errors.Is(err, ErrStaleGrant) {
		t.Errorf("renew retired generation = %v, want ErrStaleGrant", err)
	}
	if err := s.immediate(t.Context(), func(ctx context.Context, conn *sql.Conn) error {
		return requireLiveGrant(ctx, conn, g.GrantIdentity, timefmt.Format(now))
	}); !errors.Is(err, ErrStaleGrant) {
		t.Errorf("terminal authorization for the retired generation = %v, want ErrStaleGrant", err)
	}
}

func completionInput(g Grant) CompleteRequest {
	return CompleteRequest{GrantIdentity: g.GrantIdentity, OperationKey: "terminal",
		Status: "completed", Result: []byte{0, 1, 255}}
}

func TestComplete(t *testing.T) {
	t.Run("one nanosecond before expiry", func(t *testing.T) {
		now := testTime
		s := openPool(t, projectRoot(t), func() time.Time { return now })
		run := enqueueRun(t, s, "complete-run")
		acquire := acquireInput(run.RunID, "one")
		acquire.TTL = time.Nanosecond
		g := acquireGrant(t, s, acquire)
		expiry := now.Add(acquire.TTL)
		assertStoredBoundary(t, s, g, expiry)
		now = expiry.Add(-time.Nanosecond)
		req := completionInput(g)
		got, err := s.Complete(t.Context(), req)
		want := Receipt{GrantIdentity: g.GrantIdentity, Status: req.Status, TerminalAt: timefmt.Format(now), Result: req.Result}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("complete one nanosecond before stored expiry = %+v, %v; want %+v", got, err, want)
		}
		req.OperationKey = "another-terminal"
		req.Status = "failed"
		if _, err := s.Complete(t.Context(), req); !errors.Is(err, ErrStaleGrant) {
			t.Errorf("new completion after retirement = %v, want ErrStaleGrant", err)
		}
		if _, err := s.Acquire(t.Context(), acquireInput(run.RunID, "two")); !errors.Is(err, ErrUnavailable) {
			t.Errorf("acquire terminal run = %v, want ErrUnavailable", err)
		}
		if got, err := s.GetRun(t.Context(), run.RowKey); err != nil || got.Status != want.Status || got.TerminalAt != want.TerminalAt {
			t.Errorf("stored terminal run = %+v, %v; want %s at %s", got, err, want.Status, want.TerminalAt)
		}
		if got, err := s.GetGrant(t.Context(), g.RunID, g.Generation); err != nil || got.RetiredAt != want.TerminalAt {
			t.Errorf("stored terminal grant = %+v, %v; want retirement at %s", got, err, want.TerminalAt)
		}
		var settled int
		if err := s.db.QueryRow(`SELECT count(*) FROM pool_operations
			WHERE run_row=? AND kind='complete' AND generation=? AND envelope_version=1
			AND receipt IS NOT NULL AND settled_at=?`, run.RowKey, g.Generation, want.TerminalAt).Scan(&settled); err != nil || settled != 1 {
			t.Errorf("settled terminal envelopes = %d, want 1: %v", settled, err)
		}
	})
	t.Run("at expiry", func(t *testing.T) {
		now := testTime
		s := openPool(t, projectRoot(t), func() time.Time { return now })
		run := enqueueRun(t, s, "expired-complete")
		acquire := acquireInput(run.RunID, "one")
		acquire.TTL = time.Nanosecond
		g := acquireGrant(t, s, acquire)
		now = now.Add(acquire.TTL)
		assertStoredBoundary(t, s, g, now)
		req := completionInput(g)
		if _, err := s.Complete(t.Context(), req); !errors.Is(err, ErrExpired) {
			t.Errorf("complete at stored expiry = %v, want ErrExpired", err)
		}
		_ = acquireGrant(t, s, acquireInput(run.RunID, "two"))
		if _, err := s.Complete(t.Context(), req); !errors.Is(err, ErrStaleGrant) {
			t.Errorf("complete after expiry and reacquisition = %v, want ErrStaleGrant", err)
		}
		if got, err := s.GetRun(t.Context(), run.RowKey); err != nil || got.Status != "leased" || got.TerminalAt != "" {
			t.Errorf("refused completions changed the run: %+v, %v", got, err)
		}
	})
	t.Run("mismatched grant identity", func(t *testing.T) {
		s := openPool(t, projectRoot(t), func() time.Time { return testTime })
		run := enqueueRun(t, s, "mismatch-complete")
		g := acquireGrant(t, s, acquireInput(run.RunID, "one"))
		for name, change := range map[string]func(*CompleteRequest){
			"attempt":    func(r *CompleteRequest) { r.Attempt++ },
			"generation": func(r *CompleteRequest) { r.Generation++ },
			"token":      func(r *CompleteRequest) { r.LeaseToken += "-changed" },
			"worker":     func(r *CompleteRequest) { r.WorkerID += "-changed" },
			"session":    func(r *CompleteRequest) { r.SessionInstance += "-changed" },
		} {
			t.Run(name, func(t *testing.T) {
				req := completionInput(g)
				change(&req)
				if _, err := s.Complete(t.Context(), req); !errors.Is(err, ErrStaleGrant) {
					t.Fatalf("complete with changed %s = %v, want ErrStaleGrant", name, err)
				}
			})
		}
	})
}

func TestExactRetryAfterReopen(t *testing.T) {
	root := projectRoot(t)
	now := testTime
	clock := func() time.Time { return now }
	s := openPool(t, root, clock)
	run := enqueueRun(t, s, "retry-run")
	acquire := acquireInput(run.RunID, "one")
	first := acquireGrant(t, s, acquire)
	renew := RenewRequest{GrantIdentity: first.GrantIdentity, OperationKey: "renew-one", TTL: time.Minute}
	now = now.Add(500 * time.Millisecond)
	originalRenewal, err := s.Renew(t.Context(), renew)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	nextRenew := renew
	nextRenew.OperationKey = "renew-two"
	nextRenew.TTL *= 2
	next, err := s.Renew(t.Context(), nextRenew)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPool(t, root, clock)
	if got, err := s.Acquire(t.Context(), acquire); err != nil || got != first {
		t.Errorf("acquire replay after reopen = %+v, %v; want original %+v", got, err, first)
	}
	if got, err := s.Renew(t.Context(), renew); err != nil || got != originalRenewal {
		t.Errorf("renew replay after reopen = %+v, %v; want original %+v", got, err, originalRenewal)
	}
	if got, err := s.GetGrant(t.Context(), first.RunID, first.Generation); err != nil || got.ExpiresAt != next.ExpiresAt {
		t.Errorf("replaying earlier operations changed the current expiry: %+v, %v; want %s", got, err, next.ExpiresAt)
	}
	req := completionInput(first)
	original, err := s.Complete(t.Context(), req)
	if err != nil {
		t.Fatalf("record original completion before losing reply: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	s = openPool(t, root, clock)
	if got, err := s.Complete(t.Context(), req); err != nil || !reflect.DeepEqual(got, original) {
		t.Errorf("completion replay after reopen = %+v, %v; want exact receipt %+v", got, err, original)
	}
	changed := req
	changed.Result = []byte("different terminal result")
	if _, err := s.Complete(t.Context(), changed); !errors.Is(err, ErrConflict) {
		t.Errorf("changed completion replay = %v, want ErrConflict", err)
	}
	if _, err := s.Acquire(t.Context(), acquire); !errors.Is(err, ErrStaleGrant) {
		t.Errorf("acquire replay after retirement = %v, want ErrStaleGrant", err)
	}
	if _, err := s.Renew(t.Context(), renew); !errors.Is(err, ErrStaleGrant) {
		t.Errorf("renew replay after retirement = %v, want ErrStaleGrant", err)
	}
}
