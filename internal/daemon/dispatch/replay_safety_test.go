package dispatch_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runcomposition"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

// safetyWait bounds test coordination independently of the package timeout.
func safetyWait[T any](t *testing.T, ctx context.Context, ch <-chan T, waitingFor string) T {
	t.Helper()
	select {
	case value := <-ch:
		if err := ctx.Err(); err != nil {
			t.Fatalf("timed out waiting for %s: %v", waitingFor, err)
		}
		return value
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s: %v", waitingFor, ctx.Err())
		var zero T
		return zero
	}
}

type safetySessions struct {
	mu          sync.Mutex
	active      string
	count, ends int
	beforeEnd   func()
	endErr      error
}

func (s *safetySessions) BeginWorkSession(context.Context, dispatch.WorkSessionBegin) (*dispatch.WorkSessionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == "" {
		s.count++
		s.active = fmt.Sprintf("safety-session-%d", s.count)
	}
	return &dispatch.WorkSessionRecord{ID: s.active}, nil
}
func (s *safetySessions) EndWorkSession(ctx context.Context, id, status string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("unbounded cleanup")
	}
	if s.beforeEnd != nil {
		s.beforeEnd()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.endErr != nil {
		return s.endErr
	}
	s.ends++
	if s.active == id {
		s.active = ""
	}
	return nil
}

type safetyQueue struct {
	*collaborators
	sessions  *safetySessions
	lifecycle dispatch.DispatchLifecycle
	mu        sync.Mutex
	requests  []dispatch.EnqueueRequest
	err       error
}

func (q *safetyQueue) SubmitTask(_ context.Context, r dispatch.EnqueueRequest) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.requests = append(q.requests, r)
	return q.err
}
func (q *safetyQueue) ValidateRunContract(context.Context) error { return nil }
func (q *safetyQueue) set(err error)                             { q.mu.Lock(); defer q.mu.Unlock(); q.err = err }
func (q *safetyQueue) count() int                                { q.mu.Lock(); defer q.mu.Unlock(); return len(q.requests) }

type safetyResult struct{ key, run, session, status string }
type safetyPrepared struct {
	submit   func(context.Context) (safetyResult, error)
	finalize func(context.Context)
}

func safetyPrepare(ctx context.Context, d dispatch.Deps, redispatch bool, key string) (safetyPrepared, error) {
	// Independent Store instances must coordinate without any shared Go mutex.
	// The test-only short busy timeout keeps a deliberately in-flight lock from
	// costing the production five seconds; the same contention is still observed.
	d.AdmissionJournal = admissionstore.NewWithBusyTimeoutForTest(filepath.Join(d.ProjectRoot, "safety.db"), contendedJournalBusyTimeout)
	if e, ok := d.EscalationProvider.(*receiptprovider.Escalations); ok {
		e.Path = filepath.Join(d.ProjectRoot, "safety.db")
	}
	if q, ok := d.Enqueuer.(*journalBarrierQueue); ok {
		if q.collaborators == nil {
			q.collaborators = d.Hydration.Lifecycle.(*redispatchProbe).collaborators
			q.lifecycle = d.Hydration.Lifecycle
		}
		if q.sessions == nil {
			if ss, ok := d.WorkSessionBeginner.(*safetySessions); ok {
				q.sessions = ss
			} else {
				q.sessions = &safetySessions{}
			}
		}
	}
	svc := dispatch.NewService(d)
	if redispatch {
		p, e := svc.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task", Model: "model", Executor: "engine", AdmissionKey: key}, dispatch.ConfigSnapshot{})
		if e != nil {
			return safetyPrepared{}, e
		}
		return safetyPrepared{func(c context.Context) (safetyResult, error) {
			o, e := p.Submit(c)
			return safetyResult{o.AdmissionKey, o.RunID, o.SessionID, o.Status}, e
		}, p.FinalizeSession}, nil
	}
	p, e := svc.PrepareEnqueue(ctx, dispatch.EnqueueInput{TaskID: "task", Prompt: "payload", Model: "model", Executor: "engine", AdmissionKey: key}, dispatch.ConfigSnapshot{})
	if e != nil {
		return safetyPrepared{}, e
	}
	return safetyPrepared{func(c context.Context) (safetyResult, error) {
		o, e := p.Submit(c)
		return safetyResult{o.AdmissionKey, o.RunID, o.SessionID, o.Status}, e
	}, p.FinalizeSession}, nil
}
func safetyFixture(t *testing.T) (dispatch.Deps, *safetySessions, *safetyQueue) {
	t.Helper()
	d, probe := newRedispatchFixture(t)
	d.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}
	ss := &safetySessions{}
	q := &safetyQueue{collaborators: probe.collaborators, sessions: ss, lifecycle: probe}
	d.WorkSessionBeginner = ss
	d.Enqueuer = q
	return d, ss, q
}
func safetyReplay(t *testing.T, o safetyResult, err error) {
	t.Helper()
	if err == nil || (!errors.Is(err, dispatch.ErrAdmissionReplay) && !errors.Is(err, admissionstore.ErrRejected) && !errors.Is(err, admissionstore.ErrConflict) && !errors.Is(err, admissionstore.ErrRecovery) && !errors.Is(err, admissionstore.ErrEffectBusy)) || o.key == "" || o.run == "" {
		t.Fatalf("want correlated durable refusal: out=%+v err=%v", o, err)
	}
}
func TestRejectedAdmissionRetriesWithFreshSession(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		t.Run(fmt.Sprint(redispatch), func(t *testing.T) {
			d, ss, q := safetyFixture(t)
			q.set(testSubmissionRefusal{errors.New("definite rejection")})
			a, e := safetyPrepare(t.Context(), d, redispatch, "same-key")
			if e != nil {
				t.Fatal(e)
			}
			oldReplay, e := safetyPrepare(t.Context(), d, redispatch, "same-key")
			if e != nil {
				t.Fatal(e)
			}
			first, e := a.submit(t.Context())
			a.finalize(t.Context())
			if e == nil || ss.ends != 1 {
				t.Fatalf("rejection=%+v err=%v ends=%d", first, e, ss.ends)
			}
			q.set(nil)
			b, e := safetyPrepare(t.Context(), d, redispatch, "same-key")
			if e != nil {
				t.Fatal(e)
			}
			second, e := b.submit(t.Context())
			b.finalize(t.Context())
			if !redispatch {
				if !errors.Is(e, dispatch.ErrAdmissionRejected) || second.run != first.run || second.session != first.session || q.count() != 1 || ss.ends != 1 {
					t.Fatalf("enqueue key not terminal: %+v %v", second, e)
				}
				stale, err := oldReplay.submit(t.Context())
				oldReplay.finalize(t.Context())
				safetyReplay(t, stale, err)
				return
			}

			if e != nil || second.run == first.run || second.session == first.session || second.key != first.key {
				t.Fatalf("fresh admission=%+v old=%+v err=%v", second, first, e)
			}
			// Exact reconciliation state machine: a rejected replacement keeps its occurrence key but receives a new provider candidate key.
			if len(q.requests) != 2 || q.requests[0].AdmissionKey == q.requests[1].AdmissionKey {
				t.Fatalf("provider key changed: %+v", q.requests)
			}
			if redispatch && q.requests[1].Run.PredecessorRunID != "previous-run" {
				t.Fatal("rejected candidate became predecessor")
			}
			out, e := oldReplay.submit(t.Context())
			oldReplay.finalize(t.Context())
			safetyReplay(t, out, e)
			if q.count() != 2 || ss.ends != 1 {
				t.Fatal("stale replay submitted or abandoned fresh work")
			}
		})
	}
}
func TestCreatorReplayBarrier(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		for _, order := range []string{"creator-first", "replay-first", "unused-creator"} {
			t.Run(fmt.Sprintf("%v/%s", redispatch, order), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				d, ss, q := safetyFixture(t)
				a, e := safetyPrepare(ctx, d, redispatch, "key")
				if e != nil {
					t.Fatal(e)
				}
				entered, release := make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				unblock := func() { releaseOnce.Do(func() { close(release) }) }
				defer unblock()
				blocked := false
				var bindingOnce sync.Once
				d.ValidateBindings = func(string) error {
					if blocked {
						bindingOnce.Do(func() { close(entered) })
						select {
						case <-release:
						case <-ctx.Done():
						}
					}
					return nil
				}
				b, e := safetyPrepare(ctx, d, redispatch, "key")
				if e != nil {
					t.Fatal(e)
				}
				blocked = true
				type result struct {
					o safetyResult
					e error
				}
				done := make(chan result, 1)
				go func() { o, e := b.submit(ctx); done <- result{o, e} }()
				safetyWait(t, ctx, entered, "replay binding barrier")
				q.set(testSubmissionRefusal{errors.New("rejected")})
				if order == "replay-first" {
					unblock()
					r := safetyWait(t, ctx, done, "replay submission to finish")
					safetyReplay(t, r.o, r.e)
				}
				if order != "unused-creator" {
					if _, e := a.submit(ctx); e == nil {
						t.Error("creator rejection lost")
					}
				}
				a.finalize(ctx)
				if order != "replay-first" {
					unblock()
					r := safetyWait(t, ctx, done, "replay submission to finish")
					safetyReplay(t, r.o, r.e)
				}
				b.finalize(ctx)
				want := 1
				if order == "unused-creator" {
					want = 0
				}
				if q.count() != want || ss.ends != 1 {
					t.Fatalf("provider calls=%d ends=%d", q.count(), ss.ends)
				}
			})
		}
	}
}
func TestRejectedAdmissionRetainedUntilCompensationCompletes(t *testing.T) {
	shrinkDispatchCleanupGrace(t)
	for _, redispatch := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%v/fail=%v", redispatch, fail), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				d, ss, q := safetyFixture(t)
				q.set(testSubmissionRefusal{errors.New("rejected")})
				a, e := safetyPrepare(ctx, d, redispatch, "key")
				if e != nil {
					t.Fatal(e)
				}
				entered, release := make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				unblock := func() { releaseOnce.Do(func() { close(release) }) }
				defer unblock()
				var endOnce sync.Once
				ss.beforeEnd = func() {
					endOnce.Do(func() { close(entered) })
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				if fail {
					ss.endErr = errors.New("end failed")
				}
				done := make(chan struct{})
				go func() { _, _ = a.submit(ctx); a.finalize(ctx); close(done) }()
				safetyWait(t, ctx, entered, "creator session compensation to start")
				b, e := safetyPrepare(ctx, d, redispatch, "key")
				if e != nil {
					t.Fatal(e)
				}
				type result struct {
					out safetyResult
					err error
				}
				replayDone := make(chan result, 1)
				go func() { out, err := b.submit(ctx); replayDone <- result{out, err} }()
				replay := safetyWait(t, ctx, replayDone, "replay submission while creator compensation is blocked")
				out, e := replay.out, replay.err
				// Always unblock cleanup before failing an assertion.
				unblock()
				safetyWait(t, ctx, done, "creator compensation and finalization to finish")
				b.finalize(ctx)
				safetyReplay(t, out, e)
				if fail {
					c, e := safetyPrepare(ctx, d, redispatch, "key")
					if e != nil {
						t.Fatal(e)
					}
					out, e := c.submit(ctx)
					c.finalize(ctx)
					safetyReplay(t, out, e)
				}
			})
		}
	}
}
func TestReplayRefusalPrecedesModelAndExecutorResolution(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		t.Run(fmt.Sprint(redispatch), func(t *testing.T) {
			d, _, q := safetyFixture(t)
			q.set(context.DeadlineExceeded)
			a, e := safetyPrepare(t.Context(), d, redispatch, "key")
			if e != nil {
				t.Fatal(e)
			}
			q.receiptProviderFor(q).Hooks.After = func(_ context.Context, method string) error {
				if method == daemonproto.MethodEnqueue {
					return context.DeadlineExceeded
				}
				return nil
			}
			q.set(nil)
			_, _ = a.submit(t.Context())
			a.finalize(t.Context())
			for _, mode := range []string{"removed", "unavailable"} {
				t.Run(mode, func(t *testing.T) {
					d.ModelCatalog = func(context.Context) ([]string, error) {
						if mode == "removed" {
							return []string{"different-model"}, nil
						}
						return nil, errors.New("catalog unavailable")
					}
					b, e := safetyPrepare(t.Context(), d, redispatch, "key")
					if e != nil {
						t.Fatalf("fresh catalog blocked replay: %v", e)
					}
					out, e := b.submit(t.Context())
					b.finalize(t.Context())
					// Exact reconciliation state machine: retained acceptance reconciles before mutable catalogs and remains read-only.
					if e != nil || out.status != "redispatched" && out.status != "enqueued" {
						t.Fatalf("receipt replay=%+v err=%v", out, e)
					}
					if q.count() != 1 {
						t.Fatal("replay submitted")
					}
				})
			}
		})
	}
	t.Run("registry", func(t *testing.T) {
		d, _, q := safetyFixture(t)
		d.Enqueuer = nil
		reg := executor.NewExecutorRegistry()
		reg.RegisterAdapter("test", func(executor.ExecutorConfig) (executor.Executor, error) { return nil, nil })
		if e := reg.LoadFromConfig([]executor.ExecutorConfig{{Name: "one", Adapter: "test"}}); e != nil {
			t.Fatal(e)
		}
		d.Registry = reg
		d.LocalEnqueuer = q
		svc := dispatch.NewService(d)
		in := dispatch.EnqueueInput{TaskID: "task", Prompt: "payload", AdmissionKey: "key"}
		a, e := svc.PrepareEnqueue(t.Context(), in, dispatch.ConfigSnapshot{})
		if e != nil {
			t.Fatal(e)
		}
		_, _ = a.Submit(t.Context())
		if e := reg.LoadFromConfig([]executor.ExecutorConfig{{Name: "one", Adapter: "test"}, {Name: "two", Adapter: "test"}}); e != nil {
			t.Fatal(e)
		}
		b, e := dispatch.NewService(d).PrepareEnqueue(t.Context(), in, dispatch.ConfigSnapshot{})
		if e != nil {
			t.Fatalf("registry blocked replay: %v", e)
		}
		out, e := b.Submit(t.Context())
		if e != nil || out.SubmissionOutcome != dispatch.SubmissionAccepted || q.count() != 1 {
			t.Fatalf("replay=%+v err=%v", out, e)
		}
	})
}

func TestCreatorUnknownRetainsAdmission(t *testing.T) {
	for _, red := range []bool{false, true} {
		t.Run(fmt.Sprint(red), func(t *testing.T) {
			d, ss, q := safetyFixture(t)
			q.set(context.DeadlineExceeded)
			p, e := safetyPrepare(t.Context(), d, red, "unknown")
			if e != nil {
				t.Fatal(e)
			}
			first, e := p.submit(t.Context())
			if !errors.Is(e, context.DeadlineExceeded) {
				t.Fatal(e)
			}
			p.finalize(t.Context())
			q.set(nil)
			replay, e := safetyPrepare(t.Context(), d, red, "unknown")
			if e != nil {
				t.Fatal(e)
			}
			o, e := replay.submit(t.Context())
			replay.finalize(t.Context())
			// Exact reconciliation state machine: absence under an unchanged attestation permits the same frozen candidate to resend.
			if e != nil || o.key != first.key || o.run != first.run || o.session != first.session {
				t.Fatalf("retry=%+v first=%+v err=%v", o, first, e)
			}
			// Exact reconciliation state machine: before-effect uncertainty retries exactly once without abandonment.
			if q.count() != 2 || ss.ends != 0 || !reflect.DeepEqual(q.requests[0], q.requests[1]) {
				t.Fatalf("calls=%d ends=%d", q.count(), ss.ends)
			}
		})
	}
}
func TestRedispatchRestoreFailureRetainsAdmission(t *testing.T) {
	d, ss, q := safetyFixture(t)
	d.Hydration.Lifecycle.(*redispatchProbe).fail = "restore"
	q.set(testSubmissionRefusal{errors.New("rejected")})
	p, e := safetyPrepare(t.Context(), d, true, "restore-failed")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.submit(t.Context()); e == nil || !strings.Contains(e.Error(), "restore") {
		t.Fatalf("lost restoration error: %v", e)
	}
	p.finalize(t.Context())
	b, e := safetyPrepare(t.Context(), d, true, "restore-failed")
	if e != nil {
		t.Fatal(e)
	}
	o, e := b.submit(t.Context())
	b.finalize(t.Context())
	safetyReplay(t, o, e)
	if q.count() != 1 || ss.ends != 0 {
		t.Fatalf("cleanup continued after failed restore: calls=%d ends=%d", q.count(), ss.ends)
	}
}

func TestBindingAdmissionReplayFrozen(t *testing.T) {
	write := func(root, value string) {
		if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(strings.Replace(adhocWorkflowFixture, "auto: true", "auto: true, value: "+value, 1)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("pool", func(t *testing.T) {
		d, _, q := safetyFixture(t)
		d.LocalEnqueuer = q
		d.Enqueuer = nil
		d.Registry = preflightRegistry(t, nil, "engine")
		v := &configuredValidator{}
		d.GateContextValidator = v
		write(d.ProjectRoot, "original")
		a, err := safetyPrepare(t.Context(), d, false, "frozen")
		if err != nil {
			t.Fatal(err)
		}
		out, err := a.submit(t.Context())
		a.finalize(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		write(d.ProjectRoot, "changed")
		b, err := safetyPrepare(t.Context(), d, false, "frozen")
		if err != nil {
			t.Fatal(err)
		}
		replay, err := b.submit(t.Context())
		b.finalize(t.Context())
		if err != nil || out.run != replay.run || q.count() != 1 || q.requests[0].Workflow == nil || !strings.Contains(q.requests[0].Workflow.ProcessYAML, "value: original") || v.calls == 0 {
			t.Fatalf("replay=%+v err=%v queue=%+v calls=%d", replay, err, q.requests, v.calls)
		}
	})
	t.Run("adhoc", func(t *testing.T) {
		root, engine, _, a, d := adhocFixture(t, true)
		v := &configuredValidator{}
		d.GateContextValidator = v
		caps := a.Capabilities.(runcomposition.Capabilities)
		caps.GateContexts = v
		a.Capabilities = caps
		write(root, "original")
		svc := dispatch.NewService(d)
		in := adhocInput()
		in.AdmissionKey = "frozen"
		first, err := svc.Dispatch(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		calls := len(engine.roots)
		write(root, "changed")
		replay, err := svc.Dispatch(t.Context(), in)
		if !errors.Is(err, dispatch.ErrDispatchReplay) || replay.RunID != first.RunID || calls != len(engine.roots) || v.calls == 0 {
			t.Fatalf("replay=%+v err=%v calls=%d", replay, err, v.calls)
		}
	})
}
