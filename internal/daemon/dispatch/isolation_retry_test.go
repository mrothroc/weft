package dispatch_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

// reserveCountingProvider counts every Reserve the receipt provider receives,
// including idempotent replays of an earlier preparation, which reach the
// provider but never its session hook. It embeds the provider, so every other
// method and capability is unchanged.
type reserveCountingProvider struct {
	*receiptprovider.Provider
	q *reserveCountingCollaborators
}

func (p reserveCountingProvider) Reserve(ctx context.Context, v daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error) {
	p.q.reserves.Add(1)
	out, err := p.Provider.Reserve(ctx, v)
	if err == nil {
		p.q.record(providerEvent{"reserve", v.Begin.TaskID, v.PreparationID, out.SessionID})
	}
	return out, err
}

func (p reserveCountingProvider) Release(ctx context.Context, v daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error) {
	out, err := p.Provider.Release(ctx, v)
	if err == nil {
		p.q.record(providerEvent{"release", p.q.reservedTask(v.PreparationID), v.PreparationID, v.SessionID})
	}
	return out, err
}

// providerEvent is one successful Reserve or Release the provider answered,
// with the task its preparation reserved for.
type providerEvent struct{ kind, task, preparation, session string }

// reserveCountingCollaborators is the collaborators fixture whose lifecycle
// backend counts Reserve calls and logs, in order, every Reserve and Release
// the provider answered.
type reserveCountingCollaborators struct {
	*collaborators
	reserves atomic.Int32
	events   []providerEvent
}

func (q *reserveCountingCollaborators) record(e providerEvent) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.events = append(q.events, e)
}

// reservedTask is the task of the preparation's first answered Reserve.
func (q *reserveCountingCollaborators) reservedTask(preparation string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range q.events {
		if e.kind == "reserve" && e.preparation == preparation {
			return e.task
		}
	}
	return ""
}

// taskEvents is task's provider events from index from of the log on.
func (q *reserveCountingCollaborators) taskEvents(task string, from int) []providerEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []providerEvent
	for _, e := range q.events[from:] {
		if e.task == task {
			out = append(out, e)
		}
	}
	return out
}

func (q *reserveCountingCollaborators) eventCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.events)
}

func (q *reserveCountingCollaborators) providerEvents() []providerEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.events)
}

func (q *reserveCountingCollaborators) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(reserveCountingProvider{q.receiptProvider(), q}), nil
}

// newIsolationService is newService with the Reserve/Release-logging
// provider, over a journal path the isolation tests read between attempts.
func newIsolationService(t *testing.T) (string, *dispatch.Service, *reserveCountingCollaborators) {
	t.Helper()
	return newIsolationServiceWith(t, newServiceWithJournalEnqueuer)
}

// newContendedIsolationService is newIsolationService over a journal with the
// test-only short busy timeout, for the test that holds the write lock on
// purpose and waits out the bounded busy refusal.
func newContendedIsolationService(t *testing.T) (string, *dispatch.Service, *reserveCountingCollaborators) {
	t.Helper()
	return newIsolationServiceWith(t, newContendedServiceWithJournalEnqueuer)
}

func newIsolationServiceWith(t *testing.T, build func(*testing.T, string, func(*collaborators) dispatch.TaskEnqueuer) (*dispatch.Service, *collaborators)) (string, *dispatch.Service, *reserveCountingCollaborators) {
	t.Helper()
	journal := filepath.Join(t.TempDir(), "daemon.db")
	var q *reserveCountingCollaborators
	s, _ := build(t, journal, func(c *collaborators) dispatch.TaskEnqueuer {
		q = &reserveCountingCollaborators{collaborators: c}
		return q
	})
	return journal, s, q
}

// begins is how many work sessions BeginWorkSession has opened for task.
func (c *collaborators) begins(task string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionGenerations[task]
}

// ended reports whether EndWorkSession closed session id.
func (c *collaborators) ended(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.ends, func(e string) bool { return strings.HasPrefix(e, id+":") })
}

// fixtureSession is the id collaborators.BeginWorkSession gives a task's nth session.
func fixtureSession(task string, n int) string {
	if n == 1 {
		return "session-" + task
	}
	return fmt.Sprintf("session-%s-%d", task, n)
}

// sameKeyRetryable is the admission journal's documented retry set
// (docs/architecture/dispatch-submission-journal.md): a typed busy refusal, or
// an outcome whose disposition is reconciled by the same admission key.
func sameKeyRetryable(err error, status string) bool {
	if errors.Is(err, admissionstore.ErrEffectBusy) {
		return true
	}
	switch status {
	case "submission_accepted_settlement_pending", "submission_unknown", "redispatched_resolution_pending":
		return true
	}
	return false
}

// sameKeyAttempt is one preparation of a producer request. submit reports the
// outcome's status and session.
type sameKeyAttempt func() (submit func(context.Context) (status, session string, err error), finalize func(context.Context), err error)

// admitUnderSameKey drives one request through the journal's retry contract:
// every retry re-prepares with the request's own admission key, never as a
// keyless second admission. It returns the admitted session.
//
// It asserts the session lifecycle the contract implies: a task never has two
// live sessions, and every earlier session of the task is ended before a new
// one begins. That is why ends need not be empty. A new session is legitimate
// only after a Prepare-phase refusal. That refusal's own cleanup ends the
// session it began, or, when the refusal left its committed intent unreleased
// (TestBusyPreparationLockRefusalLeavesRecoveryForTheSameKeyRetry), the retry's
// unfinished-preparation recovery reserves and releases that intent before the
// retry's own Reserve. Recovery is accepted only for preparations the journal
// held unfinished for this task before the attempt, so one preparation may
// begin one session more than its own only by recovering one of them.
func admitUnderSameKey(t *testing.T, q *reserveCountingCollaborators, journal, task string, attempt sameKeyAttempt) (string, bool) {
	t.Helper()
	const maxAttempts = 200
	prepareRefused := false
	for n := 1; n <= maxAttempts; n++ {
		held, err := journalPreparations(context.Background(), journal, task)
		if err != nil {
			t.Errorf("%s: read journal: %v", task, err)
			return "", false
		}
		unfinished := map[string]bool{}
		for _, p := range held {
			if p.phase == "intent" || p.phase == "reserved" || p.phase == "release_pending" {
				unfinished[p.id] = true
			}
		}
		if len(unfinished) > 0 && !prepareRefused {
			t.Errorf("%s: %d unfinished preparations without a Prepare-phase refusal", task, len(unfinished))
			return "", false
		}
		mark, before := q.eventCount(), q.begins(task)
		submit, finalize, err := attempt()
		if err := recoveredBeforeOwnReserve(unfinished, q.taskEvents(task, mark)); err != nil {
			t.Errorf("%s: %v", task, err)
			return "", false
		}
		after := q.begins(task)
		if after > before && before > 0 && !prepareRefused {
			t.Errorf("%s: same-key replay began session %s without a Prepare-phase refusal", task, fixtureSession(task, after))
			return "", false
		}
		for g := 1; g < after; g++ {
			if !q.ended(fixtureSession(task, g)) {
				t.Errorf("%s: session %s is live beside %s", task, fixtureSession(task, g), fixtureSession(task, after))
				return "", false
			}
		}
		if err != nil {
			if sameKeyRetryable(err, "") {
				prepareRefused = true
				continue
			}
			t.Errorf("%s: prepare: %v", task, err)
			return "", false
		}
		prepareRefused = false
		status, session, err := submit(context.Background())
		finalize(context.Background())
		if err == nil {
			return session, true
		}
		if sameKeyRetryable(err, status) {
			continue
		}
		t.Errorf("%s: submit (status %q): %v", task, status, err)
		return "", false
	}
	t.Errorf("%s: not admitted after %d same-key attempts", task, maxAttempts)
	return "", false
}

// recoveredBeforeOwnReserve checks one attempt's provider events for a task:
// at most one Reserve of a preparation the journal did not hold unfinished
// before the attempt, and that Reserve only after every recovered
// preparation reserved earlier in the attempt was released.
func recoveredBeforeOwnReserve(unfinished map[string]bool, events []providerEvent) error {
	own := 0
	recovering := map[string]bool{}
	for _, e := range events {
		switch {
		case e.kind == "release":
			delete(recovering, e.preparation)
		case unfinished[e.preparation]:
			recovering[e.preparation] = true
		default:
			if own++; own > 1 || len(recovering) > 0 {
				return fmt.Errorf("preparation %s reserved while recovering %v (own reserves %d); events=%+v", e.preparation, slices.Sorted(maps.Keys(recovering)), own, events)
			}
		}
	}
	return nil
}

func TestRecoveredBeforeOwnReserve(t *testing.T) {
	reserve := func(id string) providerEvent { return providerEvent{"reserve", "task", id, "session-" + id} }
	release := func(id string) providerEvent { return providerEvent{"release", "task", id, "session-" + id} }
	for _, tc := range []struct {
		name       string
		unfinished []string
		events     []providerEvent
		ok         bool
	}{
		{"own reserve only", nil, []providerEvent{reserve("own")}, true},
		{"own reserve released by its refusal", nil, []providerEvent{reserve("own"), release("own")}, true},
		{"recovery then own reserve", []string{"old"}, []providerEvent{reserve("old"), release("old"), reserve("own")}, true},
		{"recovery refused before its release", []string{"old"}, []providerEvent{reserve("old")}, true},
		{"own reserve while recovering", []string{"old"}, []providerEvent{reserve("old"), reserve("own"), release("old")}, false},
		{"two own reserves", nil, []providerEvent{reserve("own"), release("own"), reserve("again")}, false},
		{"a preparation the journal did not hold is no recovery", nil, []providerEvent{reserve("old"), release("old"), reserve("own")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unfinished := map[string]bool{}
			for _, id := range tc.unfinished {
				unfinished[id] = true
			}
			if err := recoveredBeforeOwnReserve(unfinished, tc.events); (err == nil) != tc.ok {
				t.Fatalf("recoveredBeforeOwnReserve = %v; want ok=%v", err, tc.ok)
			}
		})
	}
}

// A same-key replay after a contended submission reuses the held session: it
// calls neither Reserve nor BeginWorkSession. The replay of a published
// admission returns from the journal lookup (enqueue.go, prepareEnqueue's
// lookupRecorded branch) before withPoolPreparation, the only path to
// Reserve. A keyless replay is a second admission: it reaches Reserve, which
// the held session refuses with CONFLICT.
func TestSameKeyReplayDoesNotBeginASession(t *testing.T) {
	shrinkDispatchCleanupGrace(t)
	for _, keyed := range []bool{true, false} {
		t.Run(map[bool]string{true: "same_key", false: "keyless_control"}[keyed], func(t *testing.T) {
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
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("journal not created: %v", err)
			}
			input := dispatch.EnqueueInput{TaskID: "task", Target: "cloud", Executor: "engine", AdmissionKey: "isolation-task"}
			first, err := s.PrepareEnqueue(context.Background(), input, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			if got := c.begins("task"); got != 1 {
				t.Fatalf("first preparation began %d sessions", got)
			}
			reserves := counted.reserves.Load()
			if reserves == 0 {
				t.Fatal("instrument failure: the first preparation reached no Reserve")
			}
			release := holdJournalWriteLock(t, path)
			out, err := first.Submit(context.Background())
			first.FinalizeSession(context.Background())
			release()
			if !sameKeyRetryable(err, out.Status) {
				t.Fatalf("contended submission = %v (status %q); want a same-key retryable refusal", err, out.Status)
			}
			if !keyed {
				input.AdmissionKey = ""
			}
			replay, err := s.PrepareEnqueue(context.Background(), input, dispatch.ConfigSnapshot{})
			if err == nil {
				defer replay.FinalizeSession(context.Background())
			}
			got, replayReserves := c.begins("task"), counted.reserves.Load()-reserves
			if keyed {
				if err != nil || got != 1 || replayReserves != 0 {
					t.Fatalf("same-key replay: begins=%d reserves=%d err=%v; want the held session reused with no Reserve or BeginWorkSession", got, replayReserves, err)
				}
				return
			}
			if replayReserves == 0 {
				t.Fatal("instrument failure: a keyless replay reached no Reserve")
			}
			// A keyless replay is a second admission for the same task, which the
			// first attempt's still-held session refuses with CONFLICT before any
			// session begins. That is the failure the isolation tests' old keyless
			// retries produced; the same-key replay above avoids it.
			if got != 1 || err == nil || !strings.Contains(err.Error(), "refused: CONFLICT") {
				t.Fatalf("instrument failure: keyless replay begins=%d err=%v; want it refused with CONFLICT and no new session", got, err)
			}
		})
	}
}
