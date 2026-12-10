package runstate

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type adhocFixture struct {
	s     *Store
	a     *adhoclease.Store
	g     adhoclease.Grant
	clock atomic.Int64
}

func newAdhocFixture(t *testing.T, task ...string) *adhocFixture {
	t.Helper()
	return newAdhocFixtureForRun(t, "run-a", task...)
}

// newAdhocFixtureForRun admits runID through the real journal mint callback and
// acquires a real grant for it; no grant or SQL row is fabricated.
func newAdhocFixtureForRun(t *testing.T, runID string, task ...string) *adhocFixture {
	t.Helper()
	f := &adhocFixture{}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	journal := admissionstore.New(path)
	r, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "local", Kind: "enqueue", Key: "key", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return runID })
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Store(time.Now().UnixNano())
	admission, err := journal.Stamp(t.Context(), r, time.Unix(0, f.clock.Load()).UTC())
	if err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(t.TempDir(), "runtime")
	if err = os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	authorityConfig := adhoclease.Config{Path: path, Layout: layout, IssuerDirectory: filepath.Join(t.TempDir(), "issuer")}
	authorityConfig.Now = func() time.Time { return time.Unix(0, f.clock.Load()).UTC() }
	f.a, err = adhoclease.Open(t.Context(), authorityConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.a.Close(); err != nil {
			t.Error(err)
		}
	})
	taskRef := ""
	if len(task) > 0 {
		taskRef = task[0]
	}
	f.g, err = f.a.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: root, TaskRef: taskRef, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	f.s = New(path)
	return f
}
func (f *adhocFixture) writer(t *testing.T) *Writer {
	t.Helper()
	w, err := NewAdhocWriter(t.Context(), f.s, f.a, f.g, nil, executor.RunStateWorkflow{Name: "opaque", Version: "1", SHA256: "digest"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func TestAdhocRunStateBindingAndExpiry(t *testing.T) {
	f := newAdhocFixture(t)
	w := f.writer(t)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	f.clock.Add(int64(2 * time.Minute))
	c, _ := w.ExecutionContext(t.Context())
	ctx := executor.WithLeaseBinding(t.Context(), f.g.Binding())
	if _, err := w.Apply(ctx, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"}); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal(err)
	}
	s, err := w.Load(t.Context(), c.Run.RunID)
	if err != nil || s.Revision != 1 {
		t.Fatal(s, err)
	}
}
func TestAdhocRunStatePhysicalFence(t *testing.T) {
	f := newAdhocFixture(t)
	w := f.writer(t)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	original := w.authority
	committed, release := make(chan struct{}), make(chan struct{})
	w.authority = executor.MutationAuthorityFunc(func(ctx context.Context, op executor.RunStateOperation, commit executor.RunStateCommit) error {
		return original.Mutate(ctx, op, func(ctx context.Context, check func(context.Context) error) error {
			err := commit(ctx, check)
			close(committed)
			<-release
			return err
		})
	})
	done := make(chan error, 1)
	go func() {
		_, err := w.Apply(executor.WithLeaseBinding(t.Context(), f.g.Binding()), 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
		done <- err
	}()
	<-committed
	fenced := make(chan error, 1)
	go func() { fenced <- f.a.Fence(t.Context(), f.g) }()
	select {
	case err := <-fenced:
		close(release)
		t.Fatal("fence crossed physical boundary", err)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-fenced; err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(executor.WithLeaseBinding(t.Context(), f.g.Binding()), 2, executor.RunStateMutation{Kind: "begin_visit", Stage: "beta"}); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("stale grant with current CAS", err)
	}
}
func TestAdhocRunStateExpiryAfterWriterWait(t *testing.T) {
	f := newAdhocFixture(t)
	w := f.writer(t)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	original := w.authority
	w.authority = executor.MutationAuthorityFunc(func(ctx context.Context, op executor.RunStateOperation, commit executor.RunStateCommit) error {
		return original.Mutate(ctx, op, func(ctx context.Context, check func(context.Context) error) error {
			db, err := sql.Open("sqlite", f.s.path)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()
			if _, err = db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
				return err
			}
			released := make(chan error, 1)
			go func() {
				time.Sleep(40 * time.Millisecond)
				f.clock.Add(int64(2 * time.Minute))
				_, e := db.ExecContext(ctx, "ROLLBACK")
				released <- e
			}()
			err = commit(ctx, check)
			return errors.Join(err, <-released)
		})
	})
	_, err := w.Apply(executor.WithLeaseBinding(t.Context(), f.g.Binding()), 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
	if !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("expiry while waiting did not refuse", err)
	}
	state, err := w.Load(t.Context(), f.g.Run.RunID)
	if err != nil || state.Revision != 1 {
		t.Fatal(state, err)
	}
}

func TestAdhocRunStateTaskSubject(t *testing.T) {
	f := newAdhocFixture(t, "item")
	b, err := f.a.RequestTaskBinding(t.Context(), f.g, "owner", "store", "author")
	if err != nil {
		t.Fatal(err)
	}
	op, err := adhoclease.NewOperation("reserve", map[string]string{"task": "item"})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.a.RecordIntent(t.Context(), f.g, op, adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	if err = f.a.WithGrantEffect(t.Context(), f.g, op, adhoclease.Acquiring, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = f.a.Confirm(t.Context(), f.g, op, f.a.Receipt(f.g, op)); err != nil {
		t.Fatal(err)
	}
	if err = f.a.RememberTaskReservation(t.Context(), f.g, b, op, []byte(`{"reserved":true}`)); err != nil {
		t.Fatal(err)
	}
	if err = f.a.ActivateTaskBinding(t.Context(), f.g, b); err != nil {
		t.Fatal(err)
	}
	workflow := executor.RunStateWorkflow{Name: "opaque", Version: "1", SHA256: "digest"}
	w, err := NewAdhocWriter(t.Context(), f.s, f.a, f.g, &b, workflow, nil)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	c, _ := w.ExecutionContext(t.Context())
	if c.Subject.TaskRef != "item" || c.AuthorRef != "author" || c.ExecutionID == c.AuthorRef {
		t.Fatal(c.Subject, c.AuthorRef)
	}
	for _, change := range []func(*adhoclease.TaskBinding){func(b *adhoclease.TaskBinding) { b.PluginOwner = "foreign" }, func(b *adhoclease.TaskBinding) { b.StoreID = "foreign" }, func(b *adhoclease.TaskBinding) { b.ActorID = "foreign" }, func(b *adhoclease.TaskBinding) { b.ReservationID = "foreign" }} {
		other := b
		change(&other)
		if _, err = NewAdhocWriter(t.Context(), f.s, f.a, f.g, &other, workflow, nil); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
			t.Fatal(err)
		}
	}
	if err = f.a.HoldTaskBinding(t.Context(), f.g, b, "held"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Apply(executor.WithLeaseBinding(t.Context(), f.g.Binding()), 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"}); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatal("inactive task binding admitted", err)
	}
	state, err := w.Load(t.Context(), f.g.Run.RunID)
	if err != nil || state.Revision != 1 {
		t.Fatal(state, err)
	}
}

type retentionCheckpoints struct {
	executor.CheckpointStore
	cleared bool
}

func (p *retentionCheckpoints) DeleteCheckpoint(context.Context, string) error {
	p.cleared = true
	return nil
}
func TestRunStateRetentionAfterTerminalAndCheckpointClear(t *testing.T) {
	f := newAdhocFixture(t)
	w := f.writer(t)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha", Anchor: "alpha"})
	apply(t, w, 2, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "engine", SessionID: "native-retained"}})
	apply(t, w, 3, executor.RunStateMutation{Kind: "complete_visit", Visit: 1})
	cp := &retentionCheckpoints{}
	source := f.a.NewReporter(f.g, nil)
	session, err := executor.NewRunEventSession(f.g.Binding(), executor.NewLegacyEventSink(f.g.Binding(), executor.LegacyEventPorts{Source: source, Checkpoints: cp, RunStates: w}), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithRunEventSession(executor.WithLeaseBinding(t.Context(), f.g.Binding()), session)
	finalizer := executor.NewRunFinalizer(ctx, executor.RunFinalizerConfig{Lease: executor.TaskLease{Run: f.g.Run, ExecutionID: f.g.OwnerID, LeaseToken: f.g.Run.Lease.Token, LeaseGeneration: f.g.Run.Lease.Generation}, Source: executor.NewSinkTaskSource(session, source), Checkpoints: executor.NewSinkCheckpointStore(session, cp)})
	if err = finalizer.Finalize(ctx, executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	if !cp.cleared {
		t.Fatal("checkpoint was not cleared")
	}
	state, err := testWriter(t, New(f.s.path), w.context).Load(t.Context(), f.g.Run.RunID)
	if err != nil || state.AffinitySessions["alpha"].SessionID != "native-retained" {
		t.Fatal(state, err)
	}
	db, err := sql.Open("sqlite", f.s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err = db.QueryRow(`SELECT state_json FROM run_states WHERE run_id=?`, f.g.Run.RunID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(f.g.Run.Lease.Token)) {
		t.Fatal("private grant serialized")
	}
}

func TestAdhocRunStateContextUsesInstantEquality(t *testing.T) {
	for _, representation := range []string{"location", "monotonic"} {
		t.Run(representation, func(t *testing.T) {
			f := newAdhocFixture(t)
			w := f.writer(t)
			original := w.context
			instant := original.Run.DispatchedAt.In(time.FixedZone("fixture", 3600))
			if representation == "monotonic" {
				now := time.Now()
				instant = now.Add(original.Run.DispatchedAt.Sub(now))
			}
			w.context.Run.DispatchedAt = instant
			if instant.String() == original.Run.DispatchedAt.String() || !w.context.Run.Equal(original.Run) {
				t.Fatal("fixture must differ structurally but identify the same instant")
			}
			ctx := executor.WithLeaseBinding(t.Context(), f.g.Binding())
			if _, err := w.Apply(ctx, 0, executor.RunStateMutation{Kind: "init"}); err != nil {
				t.Fatalf("equivalent context refused: %v", err)
			}
			equivalent := w.context
			for _, change := range []func(*executor.RunStateContext){
				func(c *executor.RunStateContext) { c.ScopeID = "foreign" },
				func(c *executor.RunStateContext) { c.Subject.Owner = "foreign" },
				func(c *executor.RunStateContext) { c.Subject.Store = "foreign" },
				func(c *executor.RunStateContext) { c.Subject.TaskRef = "foreign" },
				func(c *executor.RunStateContext) { c.AuthorRef = "foreign" },
				func(c *executor.RunStateContext) { c.Workflow.SHA256 = "foreign" },
				func(c *executor.RunStateContext) { c.ExecutionID = "foreign" },
				func(c *executor.RunStateContext) { c.SessionDirectory = "foreign" },
			} {
				w.context = equivalent
				change(&w.context)
				c := w.context
				bound := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, ExecutionID: c.ExecutionID, TaskID: c.Subject.TaskRef})
				if _, err := w.Apply(bound, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"}); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
					t.Fatalf("foreign context admitted: %v", err)
				}
			}
		})
	}
}
