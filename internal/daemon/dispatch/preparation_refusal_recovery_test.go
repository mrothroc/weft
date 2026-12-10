package dispatch_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	modernsqlite "modernc.org/sqlite"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// journalConnectionHook is the one process-wide driver hook this package
// registers; a test arms it for its own journal and disarms it afterwards.
var journalConnectionHook struct {
	once sync.Once
	fn   atomic.Pointer[func(dsn string)]
}

func onJournalConnection(t *testing.T, fn func(dsn string)) {
	t.Helper()
	journalConnectionHook.once.Do(func() {
		modernsqlite.RegisterConnectionHook(func(_ modernsqlite.ExecQuerierContext, dsn string) error {
			if f := journalConnectionHook.fn.Load(); f != nil {
				(*f)(dsn)
			}
			return nil
		})
	})
	journalConnectionHook.fn.Store(&fn)
	t.Cleanup(func() { journalConnectionHook.fn.Store(nil) })
}

// holdJournalWriteLockAfterIntent takes the journal's write lock at the first
// journal connection opened after task's preparation intent commits. That is
// the connection WithPreparationLock opens to read the intent, so
// PrepareSession has succeeded and the preparation lock's own writer
// reservation then meets genuine contention: the store's bounded busy wait,
// then its typed ErrEffectBusy.
func holdJournalWriteLockAfterIntent(t *testing.T, path, task string) (fired func() bool, release func()) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var held atomic.Bool
	dir := filepath.Base(filepath.Dir(path))
	onJournalConnection(t, func(dsn string) {
		if held.Load() || !strings.Contains(dsn, dir) {
			return
		}
		var intents int
		if conn.QueryRowContext(t.Context(), `SELECT count(*) FROM dispatch_preparations WHERE task_id=? AND phase='intent'`, task).Scan(&intents) != nil || intents == 0 {
			return
		}
		if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err == nil {
			held.Store(true)
		}
	})
	return held.Load, func() {
		journalConnectionHook.fn.Store(nil)
		if held.Load() {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
		_ = conn.Close()
		_ = db.Close()
	}
}

// journalPreparation is one dispatch preparation row of a test's own journal.
type journalPreparation struct{ id, phase, session string }

func mustJournalPreparations(t *testing.T, path, task string) []journalPreparation {
	t.Helper()
	out, err := journalPreparations(t.Context(), path, task)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// journalPreparations reads task's preparations read-only, and never creates
// the journal: before the first admission there is no journal or table yet,
// which is no preparation.
func journalPreparations(ctx context.Context, path, task string) (out []journalPreparation, err error) {
	if _, err = os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=busy_timeout(5000)"))
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var tables int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='dispatch_preparations'").Scan(&tables); err != nil || tables == 0 {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT preparation_id,phase,COALESCE(session_ref,'') FROM dispatch_preparations WHERE task_id=? ORDER BY created_at,preparation_id`, task)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var p journalPreparation
		if err = rows.Scan(&p.id, &p.phase, &p.session); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// A busy refusal between PrepareSession and the preparation lock leaves the
// journal's crash-recovery work behind. withPoolPreparation
// (provider_preparation.go) registers its release defer inside the
// WithPreparationLock closure, and WithPreparationLock refuses in lockRecord,
// before the closure runs, so the committed intent is never released. The same-key
// retry's unfinished-preparation recovery then reserves that intent at the
// provider, which begins a session, releases it, which abandons that
// session, and only then begins the retry's own. This pins exactly when the
// isolation tests may see one preparation begin two sessions. A published
// same-key replay still reaches neither Reserve nor BeginWorkSession.
//
// This documents a dispatch defect: a busy refusal must not leave a committed
// intent behind. Releasing on the lock refusal does not fix it, because that
// release meets the same contention. When the defect is fixed, the journal
// check after the refusal becomes "no unfinished preparation remains", and
// the retry's provider events become its single own Reserve.
func TestBusyPreparationLockRefusalLeavesRecoveryForTheSameKeyRetry(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "enqueue", true: "redispatch"}[redispatch], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			var counted *reserveCountingCollaborators
			s, c := newContendedServiceWithJournalEnqueuer(t, path, func(c *collaborators) dispatch.TaskEnqueuer {
				counted = &reserveCountingCollaborators{collaborators: c}
				return counted
			})
			warm, err := s.PrepareEnqueue(context.Background(), dispatch.EnqueueInput{TaskID: "warm", Target: "cloud", Executor: "engine"}, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatalf("warm-up admission: %v", err)
			}
			warm.FinalizeSession(context.Background())
			const key = "isolation-task"
			attempt := func() (func(context.Context) error, func(context.Context), error) {
				if redispatch {
					p, err := s.PrepareRedispatch(context.Background(), dispatch.RedispatchInput{TaskID: "task", Model: "model", AdmissionKey: key}, dispatch.ConfigSnapshot{})
					if err != nil {
						return nil, nil, err
					}
					return func(ctx context.Context) error { _, err := p.Submit(ctx); return err }, p.FinalizeSession, nil
				}
				p, err := s.PrepareEnqueue(context.Background(), dispatch.EnqueueInput{TaskID: "task", Target: "cloud", Executor: "engine", AdmissionKey: key}, dispatch.ConfigSnapshot{})
				if err != nil {
					return nil, nil, err
				}
				return func(ctx context.Context) error { _, err := p.Submit(ctx); return err }, p.FinalizeSession, nil
			}

			reserves, events := counted.reserves.Load(), len(counted.providerEvents())
			fired, release := holdJournalWriteLockAfterIntent(t, path, "task")
			_, _, err = attempt()
			release()
			if !fired() {
				t.Fatal("instrument failure: the write lock was never taken after the intent committed")
			}
			if !errors.Is(err, admissionstore.ErrEffectBusy) {
				t.Fatalf("refused preparation = %v; want the typed same-key busy refusal", err)
			}
			// The refusal reached no Reserve and began no session, and its intent is
			// still unreleased: a release that had run would have moved it to
			// release_pending (releasePreparation, provider_preparation.go).
			left := mustJournalPreparations(t, path, "task")
			if len(left) != 1 || left[0].phase != "intent" || left[0].session != "" {
				t.Fatalf("journal after the refusal = %+v; want one unreserved intent", left)
			}
			if got := counted.reserves.Load() - reserves; got != 0 || c.begins("task") != 0 {
				t.Fatalf("refusal reached Reserve %d times and began %d sessions; want neither", got, c.begins("task"))
			}
			original := left[0].id

			submit, finalize, err := attempt()
			if err != nil {
				t.Fatalf("same-key retry: %v", err)
			}
			got := counted.providerEvents()[events:]
			if len(got) != 3 ||
				got[0] != (providerEvent{"reserve", "task", original, "session-task"}) ||
				got[1] != (providerEvent{"release", "task", original, "session-task"}) ||
				got[2].kind != "reserve" || got[2].preparation == original || got[2].session != "session-task-2" {
				t.Fatalf("retry provider events = %+v; want the original intent reserved and released before the retry's own reserve", got)
			}
			if !c.ended("session-task") || c.ended("session-task-2") || c.begins("task") != 2 {
				t.Fatalf("retry sessions: begins=%d ends=%v; want the recovered session ended and only the retry's live", c.begins("task"), c.ends)
			}
			if after := mustJournalPreparations(t, path, "task"); len(after) != 2 || after[0].id != original || after[0].phase != "released" || after[1].phase != "published" {
				t.Fatalf("journal after the retry = %+v; want the original released and the retry published", after)
			}

			if err = submit(context.Background()); err != nil {
				t.Fatalf("submit: %v", err)
			}
			finalize(context.Background())
			reserves = counted.reserves.Load()
			_, replayFinalize, err := attempt()
			if err != nil {
				t.Fatalf("published same-key replay: %v", err)
			}
			replayFinalize(context.Background())
			if got := counted.reserves.Load() - reserves; got != 0 || c.begins("task") != 2 {
				t.Fatalf("published same-key replay reached Reserve %d times, begins=%d; want neither", got, c.begins("task"))
			}
		})
	}
}

// The isolation tests' retry driver accepts exactly the recovery above: run
// over a forced busy preparation-lock refusal, it admits the request once,
// with the recovered session ended and only the admitted session live.
func TestSameKeyDriverAcceptsTheRecoveryABusyLockRefusalLeaves(t *testing.T) {
	journal, s, q := newContendedIsolationService(t)
	warm, err := s.PrepareEnqueue(context.Background(), dispatch.EnqueueInput{TaskID: "warm", Target: "cloud", Executor: "engine"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatalf("warm-up admission: %v", err)
	}
	warm.FinalizeSession(context.Background())
	attempts := 0
	var fired func() bool
	session, ok := admitUnderSameKey(t, q, journal, "task", func() (func(context.Context) (string, string, error), func(context.Context), error) {
		if attempts++; attempts == 1 {
			var release func()
			fired, release = holdJournalWriteLockAfterIntent(t, journal, "task")
			defer release()
		}
		p, err := s.PrepareEnqueue(context.Background(), dispatch.EnqueueInput{TaskID: "task", Target: "cloud", Executor: "engine", AdmissionKey: "isolation-task"}, dispatch.ConfigSnapshot{})
		if err != nil {
			return nil, nil, err
		}
		return func(ctx context.Context) (string, string, error) {
			result, err := p.Submit(ctx)
			return result.Status, result.SessionID, err
		}, p.FinalizeSession, nil
	})
	if !fired() {
		t.Fatal("instrument failure: the write lock was never taken after the intent committed")
	}
	if !ok || session != "session-task-2" || attempts != 2 || !q.ended("session-task") || q.ended("session-task-2") {
		t.Fatalf("driver admitted %q ok=%v after %d attempts, ends=%v; want session-task-2 on the second attempt with the recovered session ended", session, ok, attempts, q.ends)
	}
}
