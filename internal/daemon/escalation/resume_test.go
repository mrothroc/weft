package escalation

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/internal/executor"
)

// mockHydrator implements executor.Hydrator for testing.
type mockHydrator struct {
	quest *executor.Quest
	err   error
}

func (m *mockHydrator) Hydrate(_ context.Context, _ map[string]any) (*executor.Quest, error) {
	return m.quest, m.err
}

// mockDispatcher records dispatch calls and returns configurable results.
type mockDispatcher struct {
	called    bool
	taskID    string
	quest     *executor.Quest
	eventChan <-chan executor.Event
	err       error
}

func (m *mockDispatcher) dispatch(_ context.Context, taskID string, quest *executor.Quest) (<-chan executor.Event, error) {
	m.called = true
	m.taskID = taskID
	m.quest = quest
	return m.eventChan, m.err
}

func TestEscalationResume_Success(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	// Create and resolve an escalation.
	esc, err := store.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-42",
		Question:     "Which database?",
		Options:      []string{"postgres", "sqlite"},
		ExecutorName: "agent-x",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}
	_, err = store.ResolveEscalation(ctx, esc.ID, "sqlite", "operator")
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}

	// Set up mock hydrator returning a quest.
	baseQuest := &executor.Quest{
		Task: executor.TaskIdentity{
			ID:    "task-42",
			Title: "Pick a DB",
		},
		Context: executor.ExecutionContext{
			Knowledge: []knowledge.ContextItem{
				{ID: "existing-1", Title: "Prior decision", Summary: "reasons"},
			},
		},
	}
	hydrator := &mockHydrator{quest: baseQuest}

	// Set up mock dispatcher.
	ch := make(chan executor.Event, 1)
	ch <- executor.CompleteEvent{Action: executor.ActionComplete, TaskID: "task-42"}
	close(ch)
	dispatcher := &mockDispatcher{eventChan: ch}

	resumer := NewResumer(store, hydrator, dispatcher.dispatch)

	events, err := resumer.Resume(ctx, esc.ID)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}

	// Verify dispatch was called.
	if !dispatcher.called {
		t.Fatal("expected dispatch to be called")
	}
	if dispatcher.taskID != "task-42" {
		t.Errorf("dispatch taskID = %q, want %q", dispatcher.taskID, "task-42")
	}

	// Verify the escalation answer was injected into knowledge.
	quest := dispatcher.quest
	found := false
	for _, kd := range quest.Context.Knowledge {
		if kd.Kind == "escalation_answer" && kd.Summary == "sqlite" {
			found = true
			if kd.Title != "Which database?" {
				t.Errorf("injected decision Title = %q, want question text", kd.Title)
			}
			break
		}
	}
	if !found {
		t.Errorf("escalation answer not found in quest knowledge; got %+v", quest.Context.Knowledge)
	}

	// Verify existing knowledge was preserved.
	if len(quest.Context.Knowledge) < 2 {
		t.Errorf("expected at least 2 knowledge entries, got %d", len(quest.Context.Knowledge))
	}

	// Drain the event channel to verify it works.
	ev := <-events
	if ev.Type() != string(executor.ActionComplete) {
		t.Errorf("event type = %q, want %q", ev.Type(), executor.ActionComplete)
	}
}

func TestEscalationResume_UnresolvedEscalation(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	// Create but do NOT resolve.
	esc, err := store.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-99",
		Question:     "Unresolved?",
		Options:      []string{"yes"},
		ExecutorName: "agent-y",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}

	hydrator := &mockHydrator{quest: &executor.Quest{}}
	dispatcher := &mockDispatcher{}
	resumer := NewResumer(store, hydrator, dispatcher.dispatch)

	_, err = resumer.Resume(ctx, esc.ID)
	if err == nil {
		t.Fatal("expected error for unresolved escalation")
	}
	if !errors.Is(err, ErrNotResolved) {
		t.Errorf("error = %v, want ErrNotResolved", err)
	}
	if dispatcher.called {
		t.Error("dispatch should not be called for unresolved escalation")
	}
}

func TestEscalationResume_EscalationNotFound(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	hydrator := &mockHydrator{quest: &executor.Quest{}}
	dispatcher := &mockDispatcher{}
	resumer := NewResumer(store, hydrator, dispatcher.dispatch)

	_, err := resumer.Resume(ctx, "nonexistent-id")
	if err == nil {
		t.Fatal("expected error for nonexistent escalation")
	}
	if dispatcher.called {
		t.Error("dispatch should not be called for missing escalation")
	}
}

func TestEscalationResume_HydrationFailure(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	esc, err := store.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-hydrate-fail",
		Question:     "Q?",
		Options:      []string{"a"},
		ExecutorName: "agent-z",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}
	_, err = store.ResolveEscalation(ctx, esc.ID, "a", "operator")
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}

	hydrator := &mockHydrator{err: errors.New("task not found in store")}
	dispatcher := &mockDispatcher{}
	resumer := NewResumer(store, hydrator, dispatcher.dispatch)

	_, err = resumer.Resume(ctx, esc.ID)
	if err == nil {
		t.Fatal("expected error for hydration failure")
	}
	if dispatcher.called {
		t.Error("dispatch should not be called when hydration fails")
	}
}

func TestEscalationResume_DispatchFailure(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	esc, err := store.CreateEscalation(ctx, &Escalation{
		TaskID:       "task-dispatch-fail",
		Question:     "Q?",
		Options:      []string{"b"},
		ExecutorName: "agent-w",
	})
	if err != nil {
		t.Fatalf("CreateEscalation: %v", err)
	}
	_, err = store.ResolveEscalation(ctx, esc.ID, "b", "operator")
	if err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}

	hydrator := &mockHydrator{quest: &executor.Quest{
		Task: executor.TaskIdentity{ID: "task-dispatch-fail", Title: "T"},
	}}
	dispatcher := &mockDispatcher{err: errors.New("executor unavailable")}
	resumer := NewResumer(store, hydrator, dispatcher.dispatch)

	_, err = resumer.Resume(ctx, esc.ID)
	if err == nil {
		t.Fatal("expected error for dispatch failure")
	}
	if !dispatcher.called {
		t.Error("dispatch should have been attempted")
	}
}
