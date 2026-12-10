package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// bindingStore records the lease binding each delete carried, so a test can
// prove a checkpoint is deleted under the acquisition that wrote it.
type bindingStore struct {
	*resumeMockCheckpointStore
	mu      sync.Mutex
	deletes []executor.LeaseBinding
	unbound int
}

func (s *bindingStore) DeleteCheckpoint(ctx context.Context, id string) error {
	s.mu.Lock()
	if b, ok := executor.LeaseBindingFromContext(ctx); ok {
		s.deletes = append(s.deletes, b)
	} else {
		s.unbound++
	}
	s.mu.Unlock()
	return s.resumeMockCheckpointStore.DeleteCheckpoint(ctx, id)
}

type unresolvableGrant struct{}

func (unresolvableGrant) ResolveRunBinding(context.Context, executor.LeaseBinding) (executor.RunBinding, error) {
	return executor.RunBinding{}, errors.New("saved grant unavailable")
}

// refusingBackend refuses every escalation.
type refusingBackend struct{ resumeMockBackend }

var errEscalationRefused = errors.New("escalation refused")

func (b *refusingBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	_ = b.resumeMockBackend.Escalate(ctx, token, event)
	return errEscalationRefused
}

func noGates(t *testing.T) *wfMockGateRunner {
	return &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		t.Fatal("no gate may run")
		return nil, nil
	}}
}

// A startup that cannot enumerate its retained checkpoints cannot know what
// it would redispatch over; it stops visibly instead of polling.
func TestResumeListFailureStopsStartup(t *testing.T) {
	store := newResumeMockCheckpointStore()
	store.listErr = errors.New("checkpoint list unavailable")
	wl := newWorkerLoopForResume(&resumeMockBackend{}, noGates(t), store)
	if err := wl.resumePendingCheckpoints(context.Background()); !errors.Is(err, store.listErr) {
		t.Fatalf("startup with a failed list = %v, want the list failure", err)
	}
}

func unusable(t *testing.T, kind string) executor.GateCheckpoint {
	cp := validCheckpoint(t)
	switch kind {
	case "expired":
		cp.ExpiresAt = time.Now().Add(-time.Hour)
	case "corrupt":
		cp.GateNames = nil
	}
	return cp
}

// A prune is a report followed by a delete. A refused report leaves the
// checkpoint as the only evidence, so it is never deleted.
func TestPruneNeverFollowsFailedEscalation(t *testing.T) {
	for _, kind := range []string{"expired", "corrupt"} {
		store := &bindingStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
		cp := unusable(t, kind)
		store.add(cp)
		backend := &refusingBackend{}
		wl := newWorkerLoopForResume(backend, noGates(t), store)
		err := wl.processCheckpoint(context.Background(), &cp)
		if !errors.Is(err, errEscalationRefused) {
			t.Fatalf("%s: prune with refused escalation = %v", kind, err)
		}
		if store.count() != 1 || len(store.deletes)+store.unbound != 0 {
			t.Fatalf("%s: checkpoint deleted after a refused escalation (rows=%d)", kind, store.count())
		}
	}
}

// Nothing is reported or deleted for a checkpoint whose acquisition cannot be
// bound: the identity it would report under is not proven.
func TestPruneBindsSavedAcquisitionFirst(t *testing.T) {
	for _, arm := range []string{"unresolvable", "no-token", "no-generation"} {
		store := &bindingStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
		cp := unusable(t, "expired")
		switch arm {
		case "no-token":
			cp.LeaseToken = ""
		case "no-generation":
			cp.LeaseGeneration = ""
		}
		store.add(cp)
		backend := &resumeMockBackend{}
		wl := newWorkerLoopForResume(backend, noGates(t), store)
		if arm == "unresolvable" {
			wl.leaser.(*fixtureRenewalLeaser).resolver = unresolvableGrant{}
		}
		err := wl.processCheckpoint(context.Background(), &cp)
		var admission *RunAdmissionError
		if !errors.As(err, &admission) {
			t.Fatalf("%s: err = %v, want run admission refusal", arm, err)
		}
		if len(backend.escalateCalls) != 0 || store.count() != 1 || len(store.deletes)+store.unbound != 0 {
			t.Fatalf("%s: reported %d, rows %d, deletes %d before binding", arm, len(backend.escalateCalls), store.count(), len(store.deletes)+store.unbound)
		}
	}
}

// Every checkpoint delete carries the captured binding of the acquisition
// that wrote the checkpoint, which a verifying store authorises it against.
func TestCheckpointDeletesCarryCapturedBinding(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, kind := range []string{"expired", "corrupt", "resumed", "missing-workspace"} {
		store := &bindingStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
		cp := unusable(t, kind)
		if kind == "missing-workspace" {
			cp.WorkspacePath = t.TempDir() + "/gone" // escalated, then cleared
		}
		store.add(cp)
		gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
			return approveResult(names[0]), nil
		}}
		wl := newWorkerLoopForResume(&resumeMockBackend{}, gates, store)
		_ = wl.processCheckpoint(context.Background(), &cp)
		if store.unbound != 0 || len(store.deletes) != 1 {
			t.Fatalf("%s: bound deletes=%d unbound=%d", kind, len(store.deletes), store.unbound)
		}
		got := store.deletes[0]
		if got.TaskID != cp.TaskID || got.Lease != (executor.LeaseRef{Token: cp.LeaseToken, Generation: cp.LeaseGeneration}) {
			t.Fatalf("%s: delete bound to %+v, want the checkpoint's acquisition", kind, got)
		}
	}
}

func blockedCheckpoint(t *testing.T, kind string, run executor.RunBinding) executor.GateCheckpoint {
	cp := unusable(t, kind)
	input := executor.GateInputHash(cp.StageOutput)
	cp.Invocations = []executor.GateInvocation{{
		ExplicitRunID: run.RunID, State: "draft", GateName: "code_review", InputHash: input,
		InvocationID: executor.GateInvocationID("scope-a", cp.TaskID, "draft", "code_review", input, run.RunID),
		Status:       executor.GateInvocationHumanBlocked, Refusal: json.RawMessage(`{"code":"REFUSED"}`),
	}}
	return cp
}

// A held refusal is the human-facing fact: it is surfaced before expiry, a
// prune or any gate, and is never pruned or redispatched.
func TestResumeSurfacesHumanBlockedFirst(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, kind := range []string{"expired", "corrupt", "valid"} {
		for _, refused := range []bool{false, true} {
			run := fixtureRun("lease-resume-1", "1")
			cp := blockedCheckpoint(t, kind, run)
			store := &bindingStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
			store.add(cp)
			var backend executor.TaskSource = &resumeMockBackend{}
			calls := func() []resumeEscalateCall { return backend.(*resumeMockBackend).escalateCalls }
			if refused {
				rb := &refusingBackend{}
				backend = rb
				calls = func() []resumeEscalateCall { return rb.escalateCalls }
			}
			wl := newWorkerLoopForResume(backend, noGates(t), store)
			wl.leaser.(*fixtureRenewalLeaser).savedRun = run
			before := checkpointCounts(t)
			_ = wl.processCheckpoint(context.Background(), &cp)
			got := calls()
			if len(got) != 1 || got[0].event.Reason != executor.EscalationReasonGateInvocationBlocked {
				t.Fatalf("%s refused=%v: escalations = %+v", kind, refused, got)
			}
			// The blocked record is what the human resolves against, and it
			// holds the identity that prevents redispatch: retained whether
			// or not the escalation was accepted.
			assertDeleteDeltas(t, before, 0, 0, 0)
			if store.count() != 1 || len(store.deletes)+store.unbound != 0 {
				t.Fatalf("%s refused=%v: blocked checkpoint deleted (rows=%d)", kind, refused, store.count())
			}
		}
	}
}

// A refusal observed while resuming a gate is retained the same way.
func TestResumeRefusalAtDispatchRetainsCheckpoint(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	run := fixtureRun("lease-resume-1", "1")
	cp := seededResumeCheckpoint(t, run.RunID, executor.GateInvocationRunning)
	store := &bindingStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	store.add(cp)
	gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		return nil, refusedGate{json.RawMessage(`{"code":"REFUSED"}`)}
	}}
	backend := &resumeMockBackend{}
	wl := newWorkerLoopForResume(backend, gates, scopedBindingStore{store})
	wl.leaser.(*fixtureRenewalLeaser).savedRun = run
	_ = wl.processCheckpoint(context.Background(), &cp)
	if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != executor.EscalationReasonGateInvocationBlocked {
		t.Fatalf("escalations = %+v", backend.escalateCalls)
	}
	if store.count() != 1 || len(store.deletes)+store.unbound != 0 {
		t.Fatalf("refused resume deleted its checkpoint (rows=%d)", store.count())
	}
}

type scopedBindingStore struct{ *bindingStore }

func (scopedBindingStore) InvocationScope() string { return "scope-a" }

// A retained blocked checkpoint whose grant no longer resolves (whether or
// not its escalation was delivered) is left in place and logged without
// stopping startup; an unbindable row without a block still stops startup.
func TestStartupLeavesEndedBlockedCheckpointInPlace(t *testing.T) {
	run := fixtureRun("lease-resume-1", "1")
	cp := blockedCheckpoint(t, "valid", run)
	store := &bindingStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	store.add(cp)
	backend := &resumeMockBackend{}
	wl := newWorkerLoopForResume(backend, noGates(t), store)
	wl.leaser.(*fixtureRenewalLeaser).resolver = unresolvableGrant{}
	logs := terminalLogs(t)
	if err := wl.resumePendingCheckpoints(context.Background()); err != nil {
		t.Fatalf("ended blocked checkpoint stopped startup: %v", err)
	}
	// The operator needs the blocked evaluation's identity to find it.
	held := cp.Invocations[0]
	for _, field := range []string{"level=ERROR", "task_id=" + cp.TaskID, "run_id=" + held.ExplicitRunID,
		"invocation_id=" + held.InvocationID, "gate=" + held.GateName, "error="} {
		if !strings.Contains(logs.text(), field) {
			t.Errorf("retained blocked checkpoint log lacks %q:\n%s", field, logs.text())
		}
	}
	if len(backend.escalateCalls) != 0 || store.count() != 1 || len(store.deletes)+store.unbound != 0 {
		t.Fatalf("ended blocked checkpoint reported %d times, rows=%d", len(backend.escalateCalls), store.count())
	}
}

// A checkpoint with no recorded invocation state for the current run (one
// written before invocation identity existed) cannot be dispatched under a
// store that verifies identity: a checkpoint records no workflow state of its
// own, so the state cannot be derived. Resume refuses on purpose with a typed
// reason, runs no gate, and clears the row after the escalation is accepted;
// the operator path is to redispatch the task as a new run.
func TestResumeRefusesCheckpointWithoutRecordedInvocationState(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	run := fixtureRun("lease-resume-1", "1")
	cp := validCheckpoint(t) // no invocations; code_review remains
	store := &bindingStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
	store.add(cp)
	backend := &resumeMockBackend{}
	wl := newWorkerLoopForResume(backend, noGates(t), scopedBindingStore{store})
	wl.leaser.(*fixtureRenewalLeaser).savedRun = run
	err := wl.processCheckpoint(context.Background(), &cp)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) || handled.Reason != executor.EscalationReasonGateInvocationStateUnrecoverable {
		t.Fatalf("resume = %v, want handled %s", err, executor.EscalationReasonGateInvocationStateUnrecoverable)
	}
	if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != executor.EscalationReasonGateInvocationStateUnrecoverable || len(backend.completeCalls) != 0 {
		t.Fatalf("escalations=%+v completes=%d", backend.escalateCalls, len(backend.completeCalls))
	}
	if store.count() != 0 || len(store.deletes) != 1 {
		t.Fatalf("refused checkpoint not cleared after accepted escalation: rows=%d deletes=%d", store.count(), len(store.deletes))
	}
}

// Without a verifying store the same checkpoint resumes as before, and a
// checkpoint with no remaining gate completes under one: neither dispatches
// an identity-bearing evaluation.
func TestResumeWithoutRecordedStateControls(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	for _, arm := range []string{"unscoped", "all-passed"} {
		run := fixtureRun("lease-resume-1", "1")
		cp := validCheckpoint(t)
		if arm == "all-passed" {
			cp.GateNames = []string{"verification"}
		}
		store := &bindingStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
		store.add(cp)
		var cs executor.CheckpointStore = store
		if arm == "all-passed" {
			cs = scopedBindingStore{store}
		}
		gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
			return approveResult(names[0]), nil
		}}
		backend := &resumeMockBackend{}
		wl := newWorkerLoopForResume(backend, gates, cs)
		wl.leaser.(*fixtureRenewalLeaser).savedRun = run
		if err := wl.processCheckpoint(context.Background(), &cp); err != nil || len(backend.completeCalls) != 1 {
			t.Fatalf("%s: resume = %v, completes=%d escalations=%+v", arm, err, len(backend.completeCalls), backend.escalateCalls)
		}
	}
}
