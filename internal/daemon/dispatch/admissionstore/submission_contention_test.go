package admissionstore

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// holdWriteLock takes the journal's write lock on its own connection until the
// returned release runs, so every other writer waits out its busy timeout.
func holdWriteLock(t *testing.T, s *Store) (release func()) {
	t.Helper()
	db, err := s.open(t.Context(), false)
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
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		_, _ = c.ExecContext(t.Context(), `ROLLBACK`)
		_ = c.Close()
		_ = db.Close()
	}
	t.Cleanup(release)
	return release
}

func readOutcome(t *testing.T, s *Store, r Record) string {
	t.Helper()
	v, err := New(s.path).ReadSubmission(t.Context(), r)
	if err != nil {
		t.Fatalf("read submission: %v", err)
	}
	return v.Outcome
}

// A contended submission is refused as ErrEffectBusy and leaves the admission
// with an empty Outcome: the stored outcome is written only when a finish
// settles an attempt, so contention at the begin (no attempt recorded) and at
// the finish (attempt recorded, result not) both stop short of it. A same-key
// retry resolves the same run and settles it, so the empty Outcome does not
// outlive the retry.
func TestContendedSubmissionIsSettledBySameKeyRetry(t *testing.T) {
	build := func(run executor.RunAdmission) ([]byte, error) { return json.Marshal(run) }
	retry := func(t *testing.T, s *Store, r Record) Record {
		t.Helper()
		again, _, err := New(s.path).Resolve(t.Context(), candidate(), func() string {
			t.Fatal("same-key retry minted a new run")
			return ""
		})
		if err != nil || again.Run.RunID != r.Run.RunID {
			t.Fatalf("same-key retry resolved %+v %v, want run %s", again.Run, err, r.Run.RunID)
		}
		return again
	}

	t.Run("begin", func(t *testing.T) {
		s, r := journalFixture(t)
		if got := readOutcome(t, s, r); got != "" {
			t.Fatalf("admitted submission outcome = %q, want empty before any attempt", got)
		}
		release := holdWriteLock(t, s)
		_, err := New(s.path).BeginSubmission(t.Context(), r, DedupContract, "ledger", time.Now(), build)
		if !errors.Is(err, ErrEffectBusy) {
			t.Fatalf("contended begin = %v, want ErrEffectBusy", err)
		}
		release()
		if got := readOutcome(t, s, r); got != "" {
			t.Fatalf("contended begin left outcome %q, want the empty outcome it refused in", got)
		}
		r = retry(t, s, r)
		a, err := New(s.path).BeginSubmission(t.Context(), r, DedupContract, "ledger", time.Now(), build)
		if err != nil {
			t.Fatalf("same-key retry begin: %v", err)
		}
		if _, err = New(s.path).FinishSubmission(t.Context(), r, a.Token, "accepted"); err != nil {
			t.Fatalf("same-key retry finish: %v", err)
		}
		if got := readOutcome(t, s, r); got != "accepted" {
			t.Fatalf("after same-key retry outcome = %q, want accepted", got)
		}
	})

	t.Run("finish", func(t *testing.T) {
		s, r := journalFixture(t)
		a, err := New(s.path).BeginSubmission(t.Context(), r, DedupContract, "ledger", time.Now(), build)
		if err != nil {
			t.Fatal(err)
		}
		release := holdWriteLock(t, s)
		if _, err = New(s.path).FinishSubmission(t.Context(), r, a.Token, "accepted"); !errors.Is(err, ErrEffectBusy) {
			t.Fatalf("contended finish = %v, want ErrEffectBusy", err)
		}
		release()
		if got := readOutcome(t, s, r); got != "" {
			t.Fatalf("contended finish left outcome %q, want the empty outcome it refused in", got)
		}
		r = retry(t, s, r)
		b, err := New(s.path).BeginSubmission(t.Context(), r, DedupContract, "ledger", time.Now(), nil)
		if err != nil {
			t.Fatalf("same-key retry begin: %v", err)
		}
		if _, err = New(s.path).FinishSubmission(t.Context(), r, b.Token, "accepted"); err != nil {
			t.Fatalf("same-key retry finish: %v", err)
		}
		if got := readOutcome(t, s, r); got != "accepted" {
			t.Fatalf("after same-key retry outcome = %q, want accepted", got)
		}
	})
}
