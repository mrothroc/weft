// Tests for Handler.ResolveEscalation. Mirrors the shape of the
// existing claim/complete tests so a future contributor can read this
// file and the rest of handler_test.go side-by-side.
//
// Covers:
//   - happy path: escalation resolved + task reopened to in_progress
//   - missing id / answer / sink validation
//   - escalation row missing -> ErrNotFound
//   - publish failure does NOT roll back the resolve or block the reopen
//   - no TaskID linkage -> resolve succeeds, Task stays nil, no error
//   - reopen failure surfaces in ReopenError without losing the resolve
//   - actor.AgentID propagates as the reopen claimant

package tasks

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeEscalationSink is an in-memory EscalationSink for the shared
// handler tests. Mirrors the storage shape of the local sqlite
// escalation.Store + cloud's UpdateEscalationStatus surface.
type fakeEscalationSink struct {
	mu        sync.Mutex
	rows      map[string]*Resolution
	failGet   bool
	failWrite bool
}

func newFakeEscalationSink() *fakeEscalationSink {
	return &fakeEscalationSink{rows: make(map[string]*Resolution)}
}

func (s *fakeEscalationSink) seed(r Resolution) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clone := r
	s.rows[r.ID] = &clone
}

func (s *fakeEscalationSink) GetEscalation(_ context.Context, id string) (*Resolution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failGet {
		return nil, errors.New("simulated get failure")
	}
	r, ok := s.rows[id]
	if !ok {
		return nil, ErrNotFound
	}
	clone := *r
	return &clone, nil
}

func (s *fakeEscalationSink) ResolveEscalation(_ context.Context, id, answer, resolvedBy string) (*Resolution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failWrite {
		return nil, errors.New("simulated write failure")
	}
	r, ok := s.rows[id]
	if !ok {
		return nil, ErrNotFound
	}
	now := time.Now()
	r.Status = "resolved"
	r.Answer = answer
	r.ResolvedBy = resolvedBy
	r.ResolvedAt = &now
	clone := *r
	return &clone, nil
}

// recordingPublisher captures published events for assertion.
type recordingPublisher struct {
	mu     sync.Mutex
	events []ResolutionEvent
	fail   bool
}

func (p *recordingPublisher) PublishResolution(_ context.Context, msg ResolutionEvent) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return errors.New("publish failed")
	}
	p.events = append(p.events, msg)
	return nil
}

func (p *recordingPublisher) seen() []ResolutionEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ResolutionEvent, len(p.events))
	copy(out, p.events)
	return out
}

// buildHandlerWithEscalation wires the shared handler with escalation
// dependencies. Mirrors buildHandler for the claim/complete tests.
func buildHandlerWithEscalation(store TaskStore, esc EscalationSink, pub ResolutionPublisher) *Handler {
	return &Handler{
		ImplementationEntry: ImplementationEntryCheck(func(context.Context, *Task) error { return nil }),
		Store:               store,
		Auth:                nullAuthorizer{},
		Process:             staticProcess{},
		Audit:               &recordingAudit{},
		Agents:              noopAgents{},
		Escalations:         esc,
		Publisher:           pub,
		Now:                 fixedTime(time.Date(2026, 5, 28, 16, 0, 0, 0, time.UTC)),
	}
}

// seedBlockedTask mirrors seedTodo but stages the task in a status the
// daemon would have left it in after publishing an escalation. The
// shared resolve_escalation handler reopens via UpdateLifecycle with
// the force-equivalent (no Process.ValidateTransition gate), so the
// source status is unconstrained.
func seedBlockedTask(s *fakeStore, id string) Task {
	t := Task{
		ID:        id,
		Title:     "Blocked task",
		ProjectID: "p1",
		Status:    StatusBlocked,
		UpdatedAt: time.Date(2026, 5, 28, 15, 0, 0, 0, time.UTC),
	}
	s.seed(t)
	return t
}

// ============================ happy path ============================

func TestResolveEscalation_HappyPath_ReopensTask(t *testing.T) {
	// An earlier fix closed a cloud-mode bug where the escalation row was
	// updated to resolved but the task was NOT reopened. The shared handler
	// now performs the reopen with the actor as claimant by construction.
	store := newFakeStore()
	seedBlockedTask(store, "task-1")
	sink := newFakeEscalationSink()
	sink.seed(Resolution{
		ID:       "esc-1",
		TaskID:   "task-1",
		Status:   "pending",
		Question: "should I proceed?",
		Metadata: map[string]string{"executor": "local-1"},
	})
	pub := &recordingPublisher{}
	h := buildHandlerWithEscalation(store, sink, pub)

	res, err := h.ResolveEscalation(context.Background(), "esc-1", "yes, proceed", Actor{AgentID: "operator-alpha"})
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}
	if res.ReopenError != nil {
		t.Fatalf("unexpected reopen error: %v", res.ReopenError)
	}

	// Escalation row was resolved.
	if res.Resolution == nil {
		t.Fatal("Resolution should be populated")
	}
	if res.Resolution.Status != "resolved" {
		t.Errorf("escalation status: got %q, want resolved", res.Resolution.Status)
	}
	if res.Resolution.Answer != "yes, proceed" {
		t.Errorf("answer: got %q, want %q", res.Resolution.Answer, "yes, proceed")
	}
	if res.Resolution.ResolvedBy != "operator-alpha" {
		t.Errorf("resolved_by: got %q, want operator-alpha", res.Resolution.ResolvedBy)
	}

	// Task was reopened to in_progress with claimant.
	if res.Task == nil {
		t.Fatal("Task should be populated after reopen")
	}
	if res.Task.Status != StatusInProgress {
		t.Errorf("post-reopen status: got %q, want in_progress", res.Task.Status)
	}
	if res.Task.ClaimedBy != "operator-alpha" {
		t.Errorf("post-reopen claimed_by: got %q, want operator-alpha", res.Task.ClaimedBy)
	}
	if res.Task.ClaimedAt == nil {
		t.Error("post-reopen claimed_at should be set (in_progress invariant)")
	}

	// Publisher saw the event.
	if got := pub.seen(); len(got) != 1 {
		t.Fatalf("publisher events: got %d, want 1", len(got))
	} else {
		if got[0].EscalationID != "esc-1" {
			t.Errorf("event escalation_id: got %q, want esc-1", got[0].EscalationID)
		}
		if got[0].TaskID != "task-1" {
			t.Errorf("event task_id: got %q, want task-1", got[0].TaskID)
		}
		if got[0].Answer != "yes, proceed" {
			t.Errorf("event answer: got %q, want %q", got[0].Answer, "yes, proceed")
		}
		if got[0].Metadata["executor"] != "local-1" {
			t.Errorf("event metadata['executor']: got %q, want local-1", got[0].Metadata["executor"])
		}
	}
}

// ============================ validation ============================

func TestResolveEscalation_MissingID(t *testing.T) {
	h := buildHandlerWithEscalation(newFakeStore(), newFakeEscalationSink(), nil)
	_, err := h.ResolveEscalation(context.Background(), "", "answer", Actor{AgentID: "op"})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestResolveEscalation_MissingAnswer(t *testing.T) {
	h := buildHandlerWithEscalation(newFakeStore(), newFakeEscalationSink(), nil)
	_, err := h.ResolveEscalation(context.Background(), "esc-1", "", Actor{AgentID: "op"})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestResolveEscalation_MissingSink(t *testing.T) {
	// nil Escalations dependency should fail with ErrInvalid up front
	// rather than crashing on a nil dereference. Defensive wiring check.
	h := &Handler{
		Store:   newFakeStore(),
		Auth:    nullAuthorizer{},
		Process: staticProcess{},
		Now:     fixedTime(time.Now()),
	}
	_, err := h.ResolveEscalation(context.Background(), "esc-1", "ans", Actor{AgentID: "op"})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for missing Escalations dep, got %v", err)
	}
}

func TestResolveEscalation_EscalationNotFound(t *testing.T) {
	h := buildHandlerWithEscalation(newFakeStore(), newFakeEscalationSink(), nil)
	_, err := h.ResolveEscalation(context.Background(), "esc-MISSING", "ans", Actor{AgentID: "op"})
	if err == nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// ============================ partial-failure paths ============================

func TestResolveEscalation_PublishFailure_DoesNotBlockReopen(t *testing.T) {
	// Publish failure is logged + ignored. The task reopen MUST still run.
	store := newFakeStore()
	seedBlockedTask(store, "task-1")
	sink := newFakeEscalationSink()
	sink.seed(Resolution{ID: "esc-1", TaskID: "task-1", Status: "pending"})
	pub := &recordingPublisher{fail: true}
	h := buildHandlerWithEscalation(store, sink, pub)

	res, err := h.ResolveEscalation(context.Background(), "esc-1", "ok", Actor{AgentID: "op"})
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}
	if res.Task == nil || res.Task.Status != StatusInProgress {
		t.Errorf("reopen should have run despite publish failure; got Task=%+v", res.Task)
	}
}

func TestResolveEscalation_NoTaskLinkage_ResolveOnly(t *testing.T) {
	// Resolution with empty TaskID should still succeed; Task left nil.
	// This is rare but the local handler explicitly guards on it (line
	// 96), so we mirror that defensively.
	sink := newFakeEscalationSink()
	sink.seed(Resolution{ID: "esc-1", TaskID: "", Status: "pending"})
	h := buildHandlerWithEscalation(newFakeStore(), sink, nil)

	res, err := h.ResolveEscalation(context.Background(), "esc-1", "ok", Actor{AgentID: "op"})
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}
	if res.Resolution == nil || res.Resolution.Status != "resolved" {
		t.Errorf("escalation should be resolved even without task linkage")
	}
	if res.Task != nil {
		t.Errorf("Task should be nil when escalation has no TaskID; got %+v", res.Task)
	}
	if res.ReopenError != nil {
		t.Errorf("ReopenError should be nil when there's no task to reopen; got %v", res.ReopenError)
	}
}

func TestResolveEscalation_ReopenFailure_SurfacedNotSwallowed(t *testing.T) {
	// If the task is missing or the OCC check fails, the resolve still
	// succeeds but ReopenError surfaces the underlying error so the
	// caller can render a degraded-mode guidance hint (matches local
	// behavior at tasks_escalations.go:105-109).
	sink := newFakeEscalationSink()
	sink.seed(Resolution{ID: "esc-1", TaskID: "task-MISSING", Status: "pending"})
	store := newFakeStore() // task-MISSING is NOT seeded
	h := buildHandlerWithEscalation(store, sink, nil)

	res, err := h.ResolveEscalation(context.Background(), "esc-1", "ok", Actor{AgentID: "op"})
	if err != nil {
		t.Fatalf("ResolveEscalation should not fail when reopen fails: %v", err)
	}
	if res.Resolution == nil || res.Resolution.Status != "resolved" {
		t.Errorf("escalation should still be resolved")
	}
	if res.Task != nil {
		t.Errorf("Task should be nil when reopen failed")
	}
	if res.ReopenError == nil {
		t.Error("ReopenError should be set so the caller can render guidance")
	}
}

func TestResolveEscalation_EmptyActor_DefaultsToOperator(t *testing.T) {
	// When the caller does not supply an actor.AgentID, the handler
	// defaults to "operator" for resolved_by + claimant. Mirrors the
	// weft-local escalationResolvedBy() fallback.
	store := newFakeStore()
	seedBlockedTask(store, "task-1")
	sink := newFakeEscalationSink()
	sink.seed(Resolution{ID: "esc-1", TaskID: "task-1", Status: "pending"})
	h := buildHandlerWithEscalation(store, sink, nil)

	res, err := h.ResolveEscalation(context.Background(), "esc-1", "ok", Actor{})
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}
	if res.Resolution.ResolvedBy != "operator" {
		t.Errorf("resolved_by: got %q, want operator", res.Resolution.ResolvedBy)
	}
	if res.Task == nil || res.Task.ClaimedBy != "operator" {
		t.Errorf("reopen claimant: got %q, want operator", res.Task.ClaimedBy)
	}
}
