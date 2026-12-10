package fleetssh

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

type committedSource struct {
	mu       sync.Mutex
	sessions map[string]CommittedSession
	err      error
	calls    int
	omit     string
}

func (s *committedSource) set(c CommittedSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = map[string]CommittedSession{}
	}
	s.sessions[c.Binding.Instance] = c
}

func (s *committedSource) CommittedSessions(_ context.Context, live []SessionBinding) ([]CommittedSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	out := []CommittedSession{}
	for _, b := range live {
		if b.Instance == s.omit {
			continue
		}
		c, ok := s.sessions[b.Instance]
		if !ok {
			c = CommittedSession{Binding: b}
		}
		out = append(out, c)
	}
	return out, nil
}

type recordedCancel struct {
	binding SessionBinding
	code    string
}

type liveSet struct {
	mu        sync.Mutex
	bindings  []SessionBinding
	cancelled []recordedCancel
	reconcile chan struct{}
}

func (l *liveSet) Live() []SessionBinding {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reconcile != nil {
		select {
		case l.reconcile <- struct{}{}:
		default:
		}
	}
	return slices.Clone(l.bindings)
}

func (l *liveSet) Cancel(b SessionBinding, cause error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var protocol *transport.ProtocolError
	code := ""
	if errors.As(cause, &protocol) {
		code = protocol.Code
	}
	l.cancelled = append(l.cancelled, recordedCancel{b, code})
}

func (l *liveSet) cancels() []recordedCancel {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.cancelled)
}

func watchBinding(instance string, revision uint64) SessionBinding {
	return SessionBinding{EnrollmentID: "enrollment-" + instance, Project: "/project", Instance: instance, Revision: revision, AuthorityEpoch: 1}
}

// TestReconcileCancelsOnlySessionsTheStoreNoLongerAdmits pins the decision
// table. A rotated session that still holds a live grant is draining in the
// store: its channel must survive even though its revision is behind.
func TestReconcileCancelsOnlySessionsTheStoreNoLongerAdmits(t *testing.T) {
	open, draining := watchBinding("open", 2), watchBinding("draining", 1)
	fenced, revoked, unknown := watchBinding("fenced", 1), watchBinding("revoked", 2), watchBinding("unknown", 1)
	source := &committedSource{}
	source.set(CommittedSession{Binding: open, Known: true, Admission: AdmissionOpen})
	source.set(CommittedSession{Binding: draining, Known: true, Admission: AdmissionDraining})
	source.set(CommittedSession{Binding: fenced, Known: true, Admission: AdmissionFenced})
	source.set(CommittedSession{Binding: revoked, Known: true, EnrollmentRevoked: true, Admission: AdmissionFenced})
	live := &liveSet{bindings: []SessionBinding{open, draining, fenced, revoked, unknown}}

	cancelled, err := ReconcileEnrollments(t.Context(), source, live)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	want := []recordedCancel{
		{fenced, codeEnrollmentChanged},
		{revoked, codeEnrollmentRevoked},
		{unknown, codeEnrollmentChanged},
	}
	if got := live.cancels(); !slices.Equal(got, want) {
		t.Fatalf("cancelled %+v, want %+v", got, want)
	}
	if !slices.Equal(cancelled, []SessionBinding{fenced, revoked, unknown}) {
		t.Errorf("returned %+v, want the three cancelled bindings in live order", cancelled)
	}
}

// A source failure or an incomplete answer cancels nothing: the store fence
// still refuses the next lease or renewal, so the reconcile fails closed
// toward keeping live grants.
func TestReconcileCancelsNothingOnSourceFailure(t *testing.T) {
	a, b := watchBinding("a", 1), watchBinding("b", 1)
	for _, tc := range []struct {
		name   string
		source *committedSource
	}{
		{"error", &committedSource{err: errors.New("store unavailable")}},
		{"incomplete", &committedSource{omit: "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.source.set(CommittedSession{Binding: a, Known: true, Admission: AdmissionFenced})
			tc.source.set(CommittedSession{Binding: b, Known: true, Admission: AdmissionFenced})
			live := &liveSet{bindings: []SessionBinding{a, b}}
			if _, err := ReconcileEnrollments(t.Context(), tc.source, live); err == nil {
				t.Fatal("reconcile accepted a failed or incomplete committed read")
			}
			if got := live.cancels(); len(got) != 0 {
				t.Fatalf("cancelled %+v after a failed committed read", got)
			}
		})
	}
}

func TestReconcileWithNoLiveChannelsReadsNothing(t *testing.T) {
	source := &committedSource{}
	if cancelled, err := ReconcileEnrollments(t.Context(), source, &liveSet{}); err != nil || len(cancelled) != 0 || source.calls != 0 {
		t.Fatalf("empty reconcile: cancelled=%v err=%v reads=%d", cancelled, err, source.calls)
	}
}

// The wake path reconciles promptly; the interval is the durable backstop.
func TestWatchEnrollmentsReconcilesOnWakeAndInterval(t *testing.T) {
	fenced := watchBinding("fenced", 1)
	t.Run("wake", func(t *testing.T) {
		source := &committedSource{}
		live := &liveSet{bindings: []SessionBinding{fenced}}
		wake := make(chan struct{}, 1)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- WatchEnrollments(ctx, source, live, wake, time.Hour) }()
		source.set(CommittedSession{Binding: fenced, Known: true, Admission: AdmissionFenced})
		wake <- struct{}{}
		waitForCancels(t, live, 1)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("watch ended with %v", err)
		}
	})
	t.Run("interval", func(t *testing.T) {
		source := &committedSource{}
		source.set(CommittedSession{Binding: fenced, Known: true, Admission: AdmissionFenced})
		live := &liveSet{bindings: []SessionBinding{fenced}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = WatchEnrollments(ctx, source, live, nil, 10*time.Millisecond) }()
		waitForCancels(t, live, 1)
	})
	t.Run("source failure keeps watching", func(t *testing.T) {
		source := &committedSource{err: errors.New("store busy")}
		live := &liveSet{bindings: []SessionBinding{fenced}, reconcile: make(chan struct{}, 1)}
		wake := make(chan struct{}, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = WatchEnrollments(ctx, source, live, wake, time.Hour) }()
		wake <- struct{}{}
		select {
		case <-live.reconcile:
		case <-time.After(10 * time.Second):
			t.Fatal("watch did not reconcile on wake")
		}
		source.mu.Lock()
		source.err = nil
		source.mu.Unlock()
		source.set(CommittedSession{Binding: fenced, Known: true, Admission: AdmissionFenced})
		wake <- struct{}{}
		waitForCancels(t, live, 1)
	})
}

func TestWatchEnrollmentsRefusesNonPositiveInterval(t *testing.T) {
	if err := WatchEnrollments(t.Context(), &committedSource{}, &liveSet{}, nil, 0); err == nil {
		t.Fatal("watch accepted a zero interval: the poll backstop would never run")
	}
}

func waitForCancels(t *testing.T, live *liveSet, n int) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for len(live.cancels()) < n {
		select {
		case <-deadline:
			t.Fatalf("cancels=%+v, want %d", live.cancels(), n)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// A closed wake channel is a finished wake source, not a stream of wakes: the
// watch falls back to its interval instead of spinning on the closed channel.
func TestWatchEnrollmentsTreatsClosedWakeAsNoWake(t *testing.T) {
	source := &committedSource{}
	live := &liveSet{bindings: []SessionBinding{watchBinding("open", 1)}}
	source.set(CommittedSession{Binding: live.bindings[0], Known: true, Admission: AdmissionOpen})
	wake := make(chan struct{})
	close(wake)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := WatchEnrollments(ctx, source, live, wake, time.Hour); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("watch ended with %v", err)
	}
	source.mu.Lock()
	reads := source.calls
	source.mu.Unlock()
	if reads > 1 {
		t.Fatalf("watch reconciled %d times on a closed wake within 200ms and a 1h interval: busy loop", reads)
	}
}

// warnRecorder captures the watch's WARN records. The package's tests do not
// run in parallel, so swapping the default logger is confined to one test.
type warnRecorder struct {
	mu      sync.Mutex
	records []map[string]string
	added   chan struct{}
}

func (r *warnRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *warnRecorder) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *warnRecorder) WithGroup(string) slog.Handler            { return r }
func (r *warnRecorder) Handle(_ context.Context, record slog.Record) error {
	if record.Level != slog.LevelWarn || record.Message != reconcileWarning {
		return nil
	}
	fields := map[string]string{}
	record.Attrs(func(a slog.Attr) bool {
		fields[a.Key] = a.Value.String()
		return true
	})
	r.mu.Lock()
	r.records = append(r.records, fields)
	r.mu.Unlock()
	r.added <- struct{}{}
	return nil
}

func (r *warnRecorder) snapshot() []map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}

func recordWarnings(t *testing.T) *warnRecorder {
	t.Helper()
	recorder := &warnRecorder{added: make(chan struct{}, 16)}
	previous := slog.Default()
	slog.SetDefault(slog.New(recorder))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return recorder
}

func (r *warnRecorder) await(t *testing.T, n int) {
	t.Helper()
	for len(r.snapshot()) < n {
		select {
		case <-r.added:
		case <-time.After(10 * time.Second):
			t.Fatalf("waited for %d reconcile warnings, have %v", n, r.snapshot())
		}
	}
}

type blockingSource struct{ entered chan struct{} }

func (s blockingSource) CommittedSessions(ctx context.Context, _ []SessionBinding) ([]CommittedSession, error) {
	close(s.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestWatchEnrollmentsWarnsWithCauseClassOnReconcileFailure(t *testing.T) {
	t.Run("failures warn once per attempt and success is silent", func(t *testing.T) {
		warnings := recordWarnings(t)
		fenced, other := watchBinding("fenced", 1), watchBinding("other", 2)
		source := &committedSource{err: errors.New("store busy")}
		source.set(CommittedSession{Binding: other, Known: true, Admission: AdmissionOpen})
		live := &liveSet{bindings: []SessionBinding{fenced, other}}
		wake := make(chan struct{}, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = WatchEnrollments(ctx, source, live, wake, time.Hour) }()

		wake <- struct{}{}
		warnings.await(t, 1)

		source.mu.Lock()
		source.err, source.omit = nil, "fenced"
		source.mu.Unlock()
		wake <- struct{}{}
		warnings.await(t, 2)

		source.mu.Lock()
		source.omit = ""
		source.mu.Unlock()
		source.set(CommittedSession{Binding: fenced, Known: true, Admission: AdmissionFenced})
		wake <- struct{}{}
		waitForCancels(t, live, 1)

		source.mu.Lock()
		source.err = errors.New("store gone")
		source.mu.Unlock()
		wake <- struct{}{}
		warnings.await(t, 3)

		got := warnings.snapshot()
		if len(got) != 3 {
			t.Fatalf("warnings = %v, want exactly one per failed attempt and none for the successful one", got)
		}
		for i, want := range []struct{ class, text string }{
			{"read_failed", "store busy"},
			{"incomplete", "omit live session fenced"},
			{"read_failed", "store gone"},
		} {
			if got[i]["cause"] != want.class || !strings.Contains(got[i]["error"], want.text) {
				t.Fatalf("warning %d = %v, want cause %q with error containing %q", i, got[i], want.class, want.text)
			}
		}
	})
	t.Run("shutdown is silent", func(t *testing.T) {
		warnings := recordWarnings(t)
		source := blockingSource{entered: make(chan struct{})}
		live := &liveSet{bindings: []SessionBinding{watchBinding("open", 1)}}
		wake := make(chan struct{}, 1)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- WatchEnrollments(ctx, source, live, wake, time.Hour) }()
		wake <- struct{}{}
		<-source.entered
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("watch ended with %v", err)
		}
		if got := warnings.snapshot(); len(got) != 0 {
			t.Fatalf("shutdown produced reconcile warnings: %v", got)
		}
	})
}
