package process

import (
	"context"
	"errors"
	"reflect"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
)

// fakePreconditionRouter records the request it was called with and returns a
// canned decision (or error). It lets the Orchestrator tests assert that
// precondition evaluation is delegated out-of-process when a router is configured.
type fakePreconditionRouter struct {
	calls    int
	lastReq  *PreconditionRouteRequest
	decision *PreconditionDecision
	err      error
}

func (f *fakePreconditionRouter) EvaluatePreconditions(_ context.Context, req *PreconditionRouteRequest) (*PreconditionDecision, error) {
	f.calls++
	f.lastReq = req
	if f.err != nil {
		return nil, f.err
	}
	return f.decision, nil
}

// buildOrchestratorEmptyPreconditions builds an Orchestrator with an EMPTY
// precondition registry — the configuration the host daemon scheduler path uses
// when a PreconditionRouter handles the store-backed checks out-of-process.
func buildOrchestratorEmptyPreconditions(t *testing.T, router PreconditionRouter) *Orchestrator {
	t.Helper()
	def, err := ParseProcessYAML([]byte(orchestratorYAML))
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}
	sm := NewStateMachine(def)
	orch, err := NewOrchestratorFromDeps(OrchestratorDeps{
		Def:                def,
		SM:                 sm,
		Preconditions:      NewPreconditionRegistry(),
		Gates:              newPopulatedRegistryForProcess(def.Name),
		PreconditionRouter: router,
	})
	if err != nil {
		t.Fatalf("NewOrchestratorFromDeps: %v", err)
	}
	return orch
}

func TestOrchestrator_PreconditionRouter_DelegatesMatchingChecks(t *testing.T) {
	router := &fakePreconditionRouter{decision: &PreconditionDecision{Allow: true}}
	orch := buildOrchestratorEmptyPreconditions(t, router)

	task := &testTask{ID: "task-1", Status: "in_progress"}

	// in_progress->completed binds the approved_design_if_required precondition.
	dec, err := orch.RequestTransition(context.Background(), task, "completed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("expected Allow=true, got false; reason: %s", dec.Reason)
	}
	if router.calls != 1 {
		t.Fatalf("expected router called exactly once, got %d", router.calls)
	}
	if router.lastReq == nil {
		t.Fatal("router request was nil")
	}
	if router.lastReq.ProcessName != "orchestrator-test" {
		t.Errorf("ProcessName = %q, want orchestrator-test", router.lastReq.ProcessName)
	}
	if router.lastReq.From != "in_progress" || router.lastReq.To != "completed" {
		t.Errorf("from/to = %s/%s, want in_progress/completed", router.lastReq.From, router.lastReq.To)
	}
	want := []string{"approved_design_if_required"}
	if !reflect.DeepEqual(router.lastReq.Checks, want) {
		t.Errorf("Checks = %v, want %v", router.lastReq.Checks, want)
	}
	if router.lastReq.Subject.ID != "task-1" || router.lastReq.Subject.Status != "in_progress" {
		t.Errorf("subject = %+v, want id=task-1 status=in_progress", router.lastReq.Subject)
	}
}

func TestOrchestrator_PreconditionRouter_DenyBlocksTransition(t *testing.T) {
	violations := []coreresult.Violation{{Type: "precondition_failed", Description: "no approved design review", Severity: "high"}}
	router := &fakePreconditionRouter{decision: &PreconditionDecision{
		Allow:      false,
		Reason:     "task task-2 has no approved design review",
		Violations: violations,
	}}
	orch := buildOrchestratorEmptyPreconditions(t, router)

	task := &testTask{ID: "task-2", Status: "in_progress"}
	dec, err := orch.RequestTransition(context.Background(), task, "completed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Allow {
		t.Fatal("expected Allow=false when router denies, got true")
	}
	if dec.Reason != "task task-2 has no approved design review" {
		t.Errorf("Reason = %q", dec.Reason)
	}
	if !reflect.DeepEqual(dec.Violations, violations) {
		t.Errorf("Violations = %v, want %v", dec.Violations, violations)
	}
}

func TestOrchestrator_PreconditionRouter_NotCalledWhenNoMatchingChecks(t *testing.T) {
	router := &fakePreconditionRouter{decision: &PreconditionDecision{Allow: false, Reason: "should not be consulted"}}
	orch := buildOrchestratorEmptyPreconditions(t, router)

	task := &testTask{ID: "task-3", Status: "todo"}

	// todo->claimed binds NO precondition; the router must not be consulted and
	// the transition must be allowed.
	dec, err := orch.RequestTransition(context.Background(), task, "claimed")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dec.Allow {
		t.Fatalf("expected Allow=true, got false; reason: %s", dec.Reason)
	}
	if router.calls != 0 {
		t.Fatalf("router must not be called when no precondition matches, got %d calls", router.calls)
	}
}

func TestOrchestrator_PreconditionRouter_ErrorPropagates(t *testing.T) {
	sentinel := errors.New("transport boom")
	router := &fakePreconditionRouter{err: sentinel}
	orch := buildOrchestratorEmptyPreconditions(t, router)

	task := &testTask{ID: "task-4", Status: "in_progress"}
	_, err := orch.RequestTransition(context.Background(), task, "completed")
	if err == nil {
		t.Fatal("expected error to propagate from router, got nil")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("expected wrapped sentinel, got %v", err)
	}
}

func TestOrchestrator_PreconditionRouter_NilDecisionIsError(t *testing.T) {
	router := &fakePreconditionRouter{decision: nil}
	orch := buildOrchestratorEmptyPreconditions(t, router)

	task := &testTask{ID: "task-5", Status: "in_progress"}
	_, err := orch.RequestTransition(context.Background(), task, "completed")
	if err == nil {
		t.Fatal("expected error for nil decision, got nil")
	}
}

func TestOrchestrator_RunGate_DefDeclaredGate_EmptyRegistry(t *testing.T) {
	// A host running an EMPTY GateRegistry must still treat a def-declared gate
	// as known (so a localGateRunner / gateRouter can handle it). Without the
	// def-declares-gate fallback, RunGate would reject "static" as unknown.
	def, err := ParseProcessYAML([]byte(orchestratorYAML))
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}
	sm := NewStateMachine(def)
	orch, err := NewOrchestratorFromDeps(OrchestratorDeps{
		Def:           def,
		SM:            sm,
		Preconditions: NewPreconditionRegistry(),
		Gates:         NewGateRegistry(),
	})
	if err != nil {
		t.Fatalf("NewOrchestratorFromDeps: %v", err)
	}

	// "static" is declared in def.Gates + bound in def.GateBindings. With an
	// empty GateRegistry and no router/local-runner, RunGate must NOT error
	// "unknown gate" — it falls through to the neutral placeholder envelope.
	res, err := orch.RunGate(context.Background(), "static", map[string]any{"x": 1})
	if err != nil {
		t.Fatalf("expected def-declared gate to be known, got error: %v", err)
	}
	if res == nil {
		t.Fatal("expected a result envelope, got nil")
	}

	// A gate neither registered nor def-declared must still error.
	if _, err := orch.RunGate(context.Background(), "nonexistent-gate", nil); err == nil {
		t.Fatal("expected unknown-gate error for a gate not declared anywhere")
	}
}
