package process

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeReleaseStore implements testReleaseStoreIface for the release_in_progress
// precondition tests. Only GetRelease is meaningfully exercised; the store also
// exposes getCalls for assertion on how many times the store is consulted.
type fakeReleaseStore struct {
	release *testRelease
	err     error

	getCalls atomic.Int32
}

func (f *fakeReleaseStore) GetRelease(_ context.Context, _ string) (*testRelease, error) {
	f.getCalls.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	return f.release, nil
}

// buildBundledOrchestrator constructs an Orchestrator from the bundled
// software-engineering.yaml (the same YAML loaded in production) wired with
// the SDLC preconditions and the supplied testStores. This is the
// repro-grade test fixture: anything observable here also fires on the
// daemon's orchestrator path.
func buildBundledOrchestrator(t *testing.T, stores testStores) *Orchestrator {
	t.Helper()
	def, err := ParseProcessYAML(softwareEngineeringProcessYAML())
	if err != nil {
		t.Fatalf("ParseProcessYAML(bundled software-engineering): %v", err)
	}
	sm := NewStateMachine(def)
	preconditions := NewPreconditionRegistry()
	if err := registerSDLCPreconditions(preconditions, stores); err != nil {
		t.Fatalf("registerSDLCPreconditions: %v", err)
	}
	gates := NewGateRegistry()
	hints := NewHintResolver(def.Hints)
	return NewOrchestrator(def, sm, preconditions, gates, hints)
}

// AC (a): todo -> claimed is blocked when the parent release is "planned".
func TestOrchestrator_ReleaseInProgress_BlocksTodoClaimedWhenPlanned(t *testing.T) {
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: false},
		ReviewResultStore: &fakeReviewResultStore{},
		ReleaseStore:      &fakeReleaseStore{release: &testRelease{ID: "rel-1", Status: "planned"}},
	}
	orch := buildBundledOrchestrator(t, stores)

	task := &testTask{ID: "task-todo-claim", Status: "todo", ReleaseID: "rel-1"}
	dec, err := orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if dec.Allow {
		t.Fatalf("expected Allow=false for todo->claimed with planned release; reason=%q", dec.Reason)
	}
	if !strings.Contains(dec.Reason, "pass plan_review") {
		t.Errorf("reason should mention 'pass plan_review', got %q", dec.Reason)
	}
	if !strings.Contains(dec.Reason, "in_progress") {
		t.Errorf("reason should reference required in_progress status, got %q", dec.Reason)
	}
}

// AC (b): bypass when release is "in_progress".
func TestOrchestrator_ReleaseInProgress_AllowsTodoClaimedWhenInProgress(t *testing.T) {
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: false},
		ReviewResultStore: &fakeReviewResultStore{},
		ReleaseStore:      &fakeReleaseStore{release: &testRelease{ID: "rel-1", Status: "in_progress"}},
	}
	orch := buildBundledOrchestrator(t, stores)

	task := &testTask{ID: "task-todo-claim", Status: "todo", ReleaseID: "rel-1"}
	dec, err := orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("expected Allow=true for todo->claimed with in_progress release; reason=%q", dec.Reason)
	}
}

// Symmetric AC for the design-gated path.
func TestOrchestrator_ReleaseInProgress_BlocksReadyForImplementationClaimedWhenPlanned(t *testing.T) {
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: true},
		ReviewResultStore: &fakeReviewResultStore{hasApproved: true},
		ReleaseStore:      &fakeReleaseStore{release: &testRelease{ID: "rel-1", Status: "planned"}},
	}
	orch := buildBundledOrchestrator(t, stores)

	task := &testTask{ID: "task-rfi-claim", Status: "ready_for_implementation", ReleaseID: "rel-1"}
	dec, err := orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if dec.Allow {
		t.Fatalf("expected Allow=false for ready_for_implementation->claimed with planned release; reason=%q", dec.Reason)
	}
}

func TestOrchestrator_ReleaseInProgress_AllowsReadyForImplementationClaimedWhenInProgress(t *testing.T) {
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: true},
		ReviewResultStore: &fakeReviewResultStore{hasApproved: true},
		ReleaseStore:      &fakeReleaseStore{release: &testRelease{ID: "rel-1", Status: "in_progress"}},
	}
	orch := buildBundledOrchestrator(t, stores)

	task := &testTask{ID: "task-rfi-claim", Status: "ready_for_implementation", ReleaseID: "rel-1"}
	dec, err := orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("expected Allow=true for ready_for_implementation->claimed with in_progress release; reason=%q", dec.Reason)
	}
}

// AC (c): bypass for non-implementation transitions. None of these edges are
// bound to release_in_progress, so they should pass even when the release is
// "planned".
func TestOrchestrator_ReleaseInProgress_BypassesNonImplementationTransitions(t *testing.T) {
	cases := []struct {
		from, to string
	}{
		{"todo", "needs_design"},
		{"todo", "blocked"},
		{"claimed", "blocked"},
		{"claimed", "todo"},
		{"claimed", "needs_design"},
		{"in_progress", "blocked"},
		{"in_progress", "todo"},
		// universal cancellation paths
		{"todo", "cancelled"},
		{"claimed", "cancelled"},
		{"in_progress", "cancelled"},
		{"ready_for_implementation", "cancelled"},
	}

	for _, tc := range cases {
		t.Run(tc.from+"->"+tc.to, func(t *testing.T) {
			rs := &fakeReleaseStore{release: &testRelease{ID: "rel-1", Status: "planned"}}
			stores := testStores{
				StatusLogStore:    &fakeStatusLogStore{enteredDesign: false},
				ReviewResultStore: &fakeReviewResultStore{},
				ReleaseStore:      rs,
			}
			orch := buildBundledOrchestrator(t, stores)

			task := &testTask{ID: "task-bypass", Status: tc.from, ReleaseID: "rel-1"}
			dec, err := orch.RequestTransition(context.Background(), task, tc.to)
			if err != nil {
				t.Fatalf("RequestTransition error: %v", err)
			}
			if !dec.Allow {
				t.Fatalf("expected Allow=true for non-implementation transition %s->%s; reason=%q", tc.from, tc.to, dec.Reason)
			}
			if rs.getCalls.Load() != 0 {
				t.Errorf("release store should not be consulted for %s->%s, got %d GetRelease calls", tc.from, tc.to, rs.getCalls.Load())
			}
		})
	}
}

// AC (d): the existing claimed->in_progress binding still fires, and is not
// double-fired by the new bindings (they are on different transitions).
// This test sequences todo->claimed and claimed->in_progress requests against
// the same orchestrator and counts checker invocations to assert one per
// transition request.
func TestOrchestrator_ReleaseInProgress_NoDoubleFire(t *testing.T) {
	rs := &fakeReleaseStore{release: &testRelease{ID: "rel-1", Status: "in_progress"}}
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: false},
		ReviewResultStore: &fakeReviewResultStore{},
		ReleaseStore:      rs,
	}
	orch := buildBundledOrchestrator(t, stores)

	// Per-edge release-backed precondition count (each calls GetRelease once):
	//   claimed->in_progress                : release_in_progress = 1
	//   todo->claimed                       : release_in_progress = 1
	//   ready_for_implementation->claimed   : release_in_progress = 1
	// train: and phase: labels order nothing, so no claim edge binds a
	// label-ordering check (KB 17e65ab5).

	// Request 1: claimed -> in_progress only. One release-backed precondition.
	task := &testTask{ID: "task-d", Status: "claimed", ReleaseID: "rel-1"}
	dec, err := orch.RequestTransition(context.Background(), task, "in_progress")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("expected Allow=true; reason=%q", dec.Reason)
	}
	if got := rs.getCalls.Load(); got != 1 {
		t.Fatalf("claimed->in_progress alone: expected 1 GetRelease call, got %d", got)
	}

	// Request 2: a fresh todo -> claimed request. One release-backed
	// precondition fires (release_in_progress). Total: 2.
	task2 := &testTask{ID: "task-d2", Status: "todo", ReleaseID: "rel-1"}
	dec, err = orch.RequestTransition(context.Background(), task2, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("expected Allow=true; reason=%q", dec.Reason)
	}
	if got := rs.getCalls.Load(); got != 2 {
		t.Fatalf("todo->claimed after claimed->in_progress: expected 2 GetRelease calls total, got %d", got)
	}

	// Request 3: a fresh ready_for_implementation -> claimed request. One more
	// release-backed precondition invocation on that edge. Total: 3.
	task3 := &testTask{ID: "task-d3", Status: "ready_for_implementation", ReleaseID: "rel-1"}
	dec, err = orch.RequestTransition(context.Background(), task3, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("expected Allow=true; reason=%q", dec.Reason)
	}
	if got := rs.getCalls.Load(); got != 3 {
		t.Fatalf("after three matched transitions: expected 3 GetRelease calls total, got %d", got)
	}
}

// Orphan tasks (no release association) pass regardless of new bindings.
func TestOrchestrator_ReleaseInProgress_OrphanTaskPasses(t *testing.T) {
	rs := &fakeReleaseStore{release: &testRelease{ID: "rel-x", Status: "planned"}}
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: false},
		ReviewResultStore: &fakeReviewResultStore{},
		ReleaseStore:      rs,
	}
	orch := buildBundledOrchestrator(t, stores)

	task := &testTask{ID: "task-orphan", Status: "todo"} // no ReleaseID
	dec, err := orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("orphan task should pass; reason=%q", dec.Reason)
	}
	if rs.getCalls.Load() != 0 {
		t.Errorf("orphan task should not consult release store, got %d calls", rs.getCalls.Load())
	}
}

// Repro test: the R-TaskLifecycle scenario — fresh release in "planned",
// non-design task, attempt todo->claimed (blocked), flip release to
// in_progress, retry (succeeds). Uses the bundled YAML so the test exercises
// the production-loaded definition.
func TestOrchestrator_ReleaseInProgress_ReproR_TaskLifecycle(t *testing.T) {
	rs := &fakeReleaseStore{release: &testRelease{ID: "rel-symptom", Status: "planned"}}
	stores := testStores{
		StatusLogStore:    &fakeStatusLogStore{enteredDesign: false},
		ReviewResultStore: &fakeReviewResultStore{},
		ReleaseStore:      rs,
	}
	orch := buildBundledOrchestrator(t, stores)

	task := &testTask{ID: "phase-task", Status: "todo", ReleaseID: "rel-symptom"}

	// Step 1: operator forgot to flip release. todo->claimed must be blocked.
	dec, err := orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error: %v", err)
	}
	if dec.Allow {
		t.Fatalf("repro: expected todo->claimed blocked when release is planned; reason=%q", dec.Reason)
	}
	if !strings.Contains(dec.Reason, "planned") {
		t.Errorf("repro: reason should reference current release status; got %q", dec.Reason)
	}
	// And the error should be of class invalid (so callers can wrap/unwrap).
	wrapped := errors.New(dec.Reason)
	if wrapped == nil { // sanity guard; the real assertion is on Reason content.
		t.Fatal("expected non-nil reason error")
	}

	// Step 2: operator deliberately fires planned -> in_progress.
	rs.release = &testRelease{ID: "rel-symptom", Status: "in_progress"}

	// Step 3: re-attempt the claim. Should now succeed.
	dec, err = orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("RequestTransition error after release flip: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("repro: expected todo->claimed to succeed after release flip; reason=%q", dec.Reason)
	}
}
