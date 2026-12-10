// Package pooltest characterizes pool execution through the host worker ports.
// A backend plugs in by constructing an isolated Harness for each scenario,
// exposing real dispatch, worker sessions and read-only observations. The same
// bodies can run against the in-process pool without a stdio implementation.
package pooltest

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
)

// Harness provisions one task per scenario. NewWorker creates an unregistered,
// independent session, including when two sessions use the same worker ID.
// Inspect reads stored state without polling or repairing the queue. Its queue
// key is the token from the grant under test; an empty key selects the sole row.
type Harness interface {
	NewWorker(id string) Worker
	Dispatch() Dispatch
	Redispatch(taskID string) Dispatch
	Advance(time.Duration)
	ProveDrain(Worker, executor.LeaseBinding)
	Inspect(taskID, queueKey string) Snapshot
}

// Worker exposes the actual worker ports and the identity to register.
type Worker struct {
	Identity worker.WorkerIdentity
	worker.TaskLeaser
	worker.WorkerLifecycle
	worker.LeaseRenewer
	worker.LeaseDecliner
	worker.TaskLocker
	executor.TaskSource
}

// Dispatch contains the observable identity returned by a submission.
type Dispatch struct {
	TaskID, RunID, SessionID, EscalationID string
}

// Snapshot records the queue disposition (queued, leased, completed or failed),
// its expiry and holder, and the task and inbox state.
type Snapshot struct {
	QueueState, QueueHolder             string
	ExpiresAt                           time.Time
	TaskStatus, LockHolder, ClaimHolder string
	PendingEscalationIDs                []string
}

// Run exercises a fresh harness in each scenario and each independent arm.
func Run(t *testing.T, newHarness func(*testing.T) Harness) {
	for _, test := range []struct {
		name string
		run  func(*testing.T, Harness)
	}{
		{"lease", lease},
		{"renewal", renewal},
		{"stale_generation", staleGeneration},
		{"exact_decline", exactDecline},
		{"completion_lock_reclaim", completionLockReclaim},
		{"escalation_redispatch", escalationRedispatch},
	} {
		t.Run(test.name, func(t *testing.T) { test.run(t, newHarness(t)) })
	}
	t.Run("bootstrap_renewal", func(t *testing.T) {
		t.Run("await_ack", func(t *testing.T) { bootstrap(t, newHarness(t), false) })
		t.Run("expired", func(t *testing.T) { bootstrap(t, newHarness(t), true) })
	})
	t.Run("terminal_complete_fail_replay", func(t *testing.T) {
		t.Run("complete", func(t *testing.T) { terminal(t, newHarness(t), true) })
		t.Run("fail", func(t *testing.T) { terminal(t, newHarness(t), false) })
	})
}

// bridge_daemon_worker_binding.go:handleLease returns the typed registration
// refusal before the separate grant-publication fence can run.
func lease(t *testing.T, h Harness) {
	d := h.Dispatch()
	w := h.NewWorker("first")
	if got, err := w.LeaseTask(t.Context()); got != nil || !errors.Is(err, executor.ErrNotRegistered) {
		t.Fatalf("unregistered poll = grant present %t, error %v, want early registration refusal", got != nil, err)
	}
	if got := h.Inspect(d.TaskID, ""); got.QueueState != "queued" {
		t.Fatalf("unregistered poll changed queue: %+v", got)
	}
	register(t, w)
	grant(t, w, d, 1)
	next := registered(t, h, "second")
	if got, err := next.LeaseTask(t.Context()); got != nil || !errors.Is(err, executor.ErrNoTasks) {
		t.Fatalf("second poll = grant present %t, error %v, want no tasks", got != nil, err)
	}
}

// queue_renewal.go:RenewLease must write the newly anchored expiry.
func renewal(t *testing.T, h Harness) {
	d := h.Dispatch()
	w := registered(t, h, "first")
	g := grant(t, w, d, 1)
	before := h.Inspect(d.TaskID, g.LeaseToken)
	step := g.LeaseTimeout / 3
	h.Advance(step)
	ack, err := w.RenewLease(bound(t, g), g.Run.Lease)
	must(t, "renew current acquisition", err)
	after := h.Inspect(d.TaskID, g.LeaseToken)
	if ack.Lease != g.Run.Lease || !ack.ServerTime.Equal(before.ExpiresAt.Add(-g.LeaseTimeout+step)) ||
		!ack.ExpiresAt.Equal(ack.ServerTime.Add(g.LeaseTimeout)) || !after.ExpiresAt.Equal(ack.ExpiresAt) ||
		after.QueueState != "leased" || after.QueueHolder != w.Identity.WorkerID {
		t.Fatalf("renewal expiry: before=%s server=%s ack=%s stored=%+v", before.ExpiresAt, ack.ServerTime, ack.ExpiresAt, after)
	}
}

// queue_acquisition.go:grantAdmission advances generation on regrant.
func staleGeneration(t *testing.T, h Harness) {
	d := h.Dispatch()
	old := registered(t, h, "first")
	g := grant(t, old, d, 1)
	h.Advance(g.LeaseTimeout)
	h.ProveDrain(old, binding(g))
	next := registered(t, h, "second")
	fresh := successor(t, next, d, g)
	before := h.Inspect(d.TaskID, fresh.LeaseToken)
	if _, err := old.RenewLease(bound(t, g), g.Run.Lease); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("old renewal = %v, want lease loss", err)
	}
	if err := old.Complete(bound(t, g), g.LeaseToken, executor.RunResult{Success: true}); err == nil {
		t.Fatal("old completion was accepted")
	}
	sameSnapshot(t, before, h.Inspect(d.TaskID, fresh.LeaseToken))
	_, err := next.RenewLease(bound(t, fresh), fresh.Run.Lease)
	must(t, "renew successor", err)
}

// queue_renewal.go:DeclineLease must match both generation and run attempt.
func exactDecline(t *testing.T, h Harness) {
	d := h.Dispatch()
	old := registered(t, h, "same")
	g := grant(t, old, d, 1)
	before := h.Inspect(d.TaskID, g.LeaseToken)
	step := g.LeaseTimeout / 3
	h.Advance(step)
	must(t, "decline current acquisition", old.DeclineLease(bound(t, g), g.Run.Lease))
	declined := h.Inspect(d.TaskID, g.LeaseToken)
	before.ExpiresAt = before.ExpiresAt.Add(-g.LeaseTimeout + step)
	sameSnapshot(t, before, declined)

	// Decline cuts short the grant; process capacity also needs a drain proof.
	h.ProveDrain(old, binding(g))
	next := registered(t, h, "same")
	fresh := successor(t, next, d, g)
	saved := h.Inspect(d.TaskID, fresh.LeaseToken)
	if err := old.DeclineLease(bound(t, g), g.Run.Lease); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("old decline = %v, want exact-acquisition refusal", err)
	}
	sameSnapshot(t, saved, h.Inspect(d.TaskID, fresh.LeaseToken))
}

// bridge_daemon_worker_terminal.go:reportTerminal sweeps and releases the lock.
// bridge_daemon_mutation.go:mutateExecution accepts an exact same-session replay.
func terminal(t *testing.T, h Harness, complete bool) {
	d := h.Dispatch()
	w := registered(t, h, "first")
	g := grant(t, w, d, 1)
	ctx := lockAndAck(t, h, w, g)
	report := func() error {
		if complete {
			return w.Complete(ctx, g.LeaseToken, executor.RunResult{Success: true, Output: "done"})
		}
		return w.Fail(withDrain(ctx), g.LeaseToken, "fixture failure")
	}
	must(t, "terminal report", report())
	terminalState, taskStatus := "failed", "blocked"
	if complete {
		terminalState, taskStatus = "completed", "completed"
	}
	first := h.Inspect(d.TaskID, g.LeaseToken)
	assertTerminal(t, first, terminalState, taskStatus)
	must(t, "exact same-session terminal replay", report())
	sameSnapshot(t, first, h.Inspect(d.TaskID, g.LeaseToken))
}

// task_completion_lock.go:PrepareCompletionLock checks the old holder's generation.
func completionLockReclaim(t *testing.T, h Harness) {
	d := h.Dispatch()
	old := registered(t, h, "first")
	g := grant(t, old, d, 1)
	ctx := lockAndAck(t, h, old, g)
	h.Advance(g.LeaseTimeout)
	h.ProveDrain(old, binding(g))
	next := registered(t, h, "second")
	fresh := successor(t, next, d, g)
	if got := h.Inspect(d.TaskID, fresh.LeaseToken); got.LockHolder != old.Identity.WorkerID {
		t.Fatalf("fixture lost the old lock before reclaim: %+v", got)
	}
	must(t, "reclaim old completion lock", next.LockTask(bound(t, fresh), d.TaskID, next.Identity.WorkerID))
	saved := h.Inspect(d.TaskID, fresh.LeaseToken)
	if saved.LockHolder != next.Identity.WorkerID {
		t.Fatalf("completion lock was not reclaimed: %+v", saved)
	}
	if err := old.UnlockTask(ctx, d.TaskID, old.Identity.WorkerID); err == nil {
		t.Fatal("delayed old unlock was accepted")
	}
	sameSnapshot(t, saved, h.Inspect(d.TaskID, fresh.LeaseToken))
}

// queue_terminal.go:pauseForEscalation writes the outbox in the pause transaction.
// dispatch/admission.go:resolveRedispatch carries the predecessor run identity.
// bridge_daemon_lock.go:handleLock adopts the redispatch claim.
func escalationRedispatch(t *testing.T, h Harness) {
	first := h.Dispatch()
	w := registered(t, h, "first")
	old := grant(t, w, first, 1)
	ctx := withDrain(lockAndAck(t, h, w, old))
	must(t, "escalate", w.Escalate(ctx, old.LeaseToken, executor.EscalationEvent{
		TaskID: first.TaskID, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Continue with another worker?",
	}))
	paused := h.Inspect(first.TaskID, old.LeaseToken)
	assertTerminal(t, paused, "failed", "escalated")
	if len(paused.PendingEscalationIDs) != 1 || paused.PendingEscalationIDs[0] == "" {
		t.Fatalf("pause did not publish one pending escalation: %+v", paused)
	}
	next := registered(t, h, "second")
	d := h.Redispatch(first.TaskID)
	if d.TaskID != first.TaskID || d.EscalationID != paused.PendingEscalationIDs[0] ||
		d.RunID == first.RunID || d.SessionID == "" || first.SessionID == "" || d.SessionID == first.SessionID {
		t.Fatalf("wrong redispatch identity: first=%+v next=%+v", first, d)
	}
	fresh := grant(t, next, d, 1)
	if fresh.Run.PredecessorRunID != old.Run.RunID {
		t.Fatalf("redispatch predecessor = %q, want %q", fresh.Run.PredecessorRunID, old.Run.RunID)
	}
	before := h.Inspect(d.TaskID, fresh.LeaseToken)
	if before.ClaimHolder == "" || before.ClaimHolder == next.Identity.WorkerID || len(before.PendingEscalationIDs) != 0 {
		t.Fatalf("redispatch did not reserve claim and resolve inbox item: %+v", before)
	}
	must(t, "take completion lock and adopt claim", next.LockTask(bound(t, fresh), d.TaskID, next.Identity.WorkerID))
	if got := h.Inspect(d.TaskID, fresh.LeaseToken); got.ClaimHolder != next.Identity.WorkerID || got.LockHolder != next.Identity.WorkerID {
		t.Fatalf("redispatch claim was not adopted: %+v", got)
	}
}

// run_once.go:RunOnce waits for bootstrap renewal before external effects.
// queue_authority.go:leaseLivenessPredicate refuses renewal at expiry.
func bootstrap(t *testing.T, h Harness, expired bool) {
	d := h.Dispatch()
	w := registered(t, h, "first")
	g := grant(t, w, d, 1)
	if expired {
		h.Advance(g.LeaseTimeout)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	ack := make(chan error, 1)
	release := make(chan struct{})
	authority := bootstrapAuthority{w, ack, release}
	probe := &bootstrapProbe{TaskLocker: w.TaskLocker, root: t.TempDir()}
	runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{
		Reporter: w.TaskSource, Locker: probe, LockerID: w.Identity.WorkerID, Provisioner: probe,
		Gates: probe, PromptContextExtractor: worker.DefaultPromptContextExtractor(),
		ExecutionSettingsVersion: g.Contract.ExecutionSettingsVersion,
		EngineFactory: func(string) (executor.RuntimeEngine, error) {
			probe.factories.Add(1)
			return probe, nil
		},
	})
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := runner.RunOnce(ctx, worker.RunInput{
			Lease: *g, Authority: authority, NextSequence: 1,
			RenewalCadence: time.Hour, ResultExpectation: "observational",
		})
		result <- err
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case err := <-ack:
		if (expired && !errors.Is(err, executor.ErrLeaseLost)) || (!expired && err != nil) {
			t.Fatalf("bootstrap renewal at expired=%t: %v", expired, err)
		}
	case err := <-result:
		t.Fatalf("execution returned before bootstrap renewal: %v", err)
	case <-ctx.Done():
		t.Fatal("no bootstrap renewal reached the provider")
	}
	probe.assertUntouched(t)
	close(release)
	select {
	case err := <-result:
		if expired {
			if !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("expired bootstrap result = %v, want lease loss", err)
			}
			probe.assertUntouched(t)
		} else if probe.locks.Load() != 1 || probe.provisions.Load() != 1 || probe.engines.Load() != 1 {
			t.Fatalf("bootstrap did not reach lock, provisioning and engine after ACK: %v (lock=%d, provision=%d, engine=%d)", err, probe.locks.Load(), probe.provisions.Load(), probe.engines.Load())
		}
	case <-ctx.Done():
		t.Fatal("execution did not settle after renewal reply")
	}
}

type bootstrapAuthority struct {
	Worker
	ack     chan<- error
	release <-chan struct{}
}

func (a bootstrapAuthority) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	ack, err := a.Worker.RenewLease(ctx, ref)
	a.ack <- err
	select {
	case <-a.release:
		return ack, err
	case <-ctx.Done():
		return worker.LeaseRenewal{}, ctx.Err()
	}
}

var errBootstrapProbe = errors.New("bootstrap probe engine stopped after entry")

type bootstrapProbe struct {
	worker.TaskLocker
	root                                         string
	locks, provisions, factories, engines, gates atomic.Int32
}

// RunGates counts gate runs; a gate is an effect, so none may run before the
// bootstrap renewal is acknowledged.
func (p *bootstrapProbe) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	p.gates.Add(1)
	return &gate.RunResult{Accepted: true}, nil
}

func (p *bootstrapProbe) LockTask(ctx context.Context, task, holder string) error {
	p.locks.Add(1)
	return p.TaskLocker.LockTask(ctx, task, holder)
}

func (p *bootstrapProbe) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	p.provisions.Add(1)
	return &executor.Workspace{ID: "bootstrap-probe", RootDir: p.root, Mode: executor.ModeTmpdir}, nil
}

func (p *bootstrapProbe) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	p.engines.Add(1)
	return gate.StageOutput{}, errBootstrapProbe
}

func (*bootstrapProbe) Cleanup(context.Context, *executor.Workspace) error { return nil }

func (p *bootstrapProbe) assertUntouched(t *testing.T) {
	t.Helper()
	if p.locks.Load() != 0 || p.provisions.Load() != 0 || p.factories.Load() != 0 || p.engines.Load() != 0 || p.gates.Load() != 0 {
		t.Fatalf("effects before a valid bootstrap ACK: lock=%d, provision=%d, factory=%d, engine=%d, gates=%d", p.locks.Load(), p.provisions.Load(), p.factories.Load(), p.engines.Load(), p.gates.Load())
	}
}

func must(t *testing.T, op string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
}

func register(t *testing.T, w Worker) {
	t.Helper()
	r, err := w.Register(t.Context(), w.Identity)
	must(t, "register worker", err)
	if !r.Accepted || r.WorkerID != w.Identity.WorkerID {
		t.Fatalf("registration = %+v, want accepted worker %q", r, w.Identity.WorkerID)
	}
}

func registered(t *testing.T, h Harness, id string) Worker {
	t.Helper()
	w := h.NewWorker(id)
	register(t, w)
	return w
}

func binding(g *executor.TaskLease) executor.LeaseBinding {
	return executor.LeaseBinding{TaskID: g.TaskID, ExecutionID: g.ExecutionID, Lease: g.Run.Lease, Run: g.Run}
}

func bound(t *testing.T, g *executor.TaskLease) context.Context {
	return executor.WithLeaseBinding(t.Context(), binding(g))
}

func grant(t *testing.T, w Worker, d Dispatch, attempt uint64) *executor.TaskLease {
	t.Helper()
	g, err := w.LeaseTask(t.Context())
	must(t, "acquire lease", err)
	if g == nil || d.RunID == "" || g.Run.RunID != d.RunID || g.TaskID != d.TaskID ||
		g.Run.Attempt != attempt || g.LeaseTimeout <= 0 || g.ExecutionID == "" ||
		g.Run.Lease.Token != g.LeaseToken || g.Run.Lease.Generation != g.LeaseGeneration {
		t.Fatalf("wrong grant for run %q at attempt %d", d.RunID, attempt)
	}
	must(t, "validate run binding", g.Run.Validate())
	return g
}

func successor(t *testing.T, w Worker, d Dispatch, old *executor.TaskLease) *executor.TaskLease {
	t.Helper()
	fresh := grant(t, w, d, old.Run.Attempt+1)
	if fresh.LeaseToken != old.LeaseToken || fresh.LeaseGeneration == old.LeaseGeneration || fresh.ExecutionID == old.ExecutionID {
		t.Fatal("regrant did not retain the queue row and advance generation and execution identity")
	}
	return fresh
}

func lockAndAck(t *testing.T, h Harness, w Worker, g *executor.TaskLease) context.Context {
	t.Helper()
	ctx := bound(t, g)
	must(t, "lock task", w.LockTask(ctx, g.TaskID, w.Identity.WorkerID))
	must(t, "ack task", w.AckTask(ctx, g.LeaseToken))
	if got := h.Inspect(g.TaskID, g.LeaseToken); got.LockHolder != w.Identity.WorkerID || got.QueueState != "leased" {
		t.Fatalf("acknowledged grant has no completion lock: %+v", got)
	}
	return ctx
}

func withDrain(ctx context.Context) context.Context {
	return executor.WithProcessDrainEvidence(ctx, executor.DrainEvidence{State: "proven_drained",
		Evidence: []execproc.ProcessEvidence{{Nonce: "pool-characterization", NotStarted: true, DrainKnown: true}}})
}

func assertTerminal(t *testing.T, got Snapshot, queue, status string) {
	t.Helper()
	if got.QueueState != queue || !got.ExpiresAt.IsZero() || got.TaskStatus != status || got.LockHolder != "" {
		t.Fatalf("terminal state = %+v, want queue %q, task %q, no expiry or lock", got, queue, status)
	}
}

func sameSnapshot(t *testing.T, want, got Snapshot) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("stored state changed: want %+v, got %+v", want, got)
	}
}
