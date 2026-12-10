package tasks

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type implementationCompletionTarget struct{ DefaultProcessResolver }

func (implementationCompletionTarget) CompletionTarget(context.Context, *Task) (Status, error) {
	return StatusInProgress, nil
}

func TestSharedImplementationEntryTarget(t *testing.T) {
	// This generic provider store accepts its process's literal completion
	// target. Local SQLite completion separately retains claimant invariants.
	store := newFakeStore()
	current := seedTodo(store, "dependent")
	current.Status, current.ClaimedBy = StatusClaimed, "owner"
	store.seed(current)
	h := buildHandler(store, nullAuthorizer{}, &recordingAudit{})
	h.Process = implementationCompletionTarget{}
	completed := false
	h.ImplementationEntry = ImplementationEntryCheck(func(context.Context, *Task) error {
		if !completed {
			return fmt.Errorf("unfinished blocking task ids: prerequisite: %w", ErrInvalid)
		}
		return nil
	})
	ctx := context.Background()
	t.Run("blocked", func(t *testing.T) {
		_, err := h.Complete(ctx, current.ID, "implementation target", Actor{AgentID: "owner"})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "prerequisite") {
			t.Errorf("target must consult entry policy: %v", err)
		}
		after, _ := store.GetTask(ctx, current.ID)
		if !reflect.DeepEqual(after, &current) {
			t.Error("blocked custom completion target mutated task")
		}
	})
	store.seed(current)
	completed = true
	t.Run("completed", func(t *testing.T) {
		result, err := h.Complete(ctx, current.ID, "implementation target", Actor{AgentID: "owner"})
		if err != nil || result.Task.Status != StatusInProgress {
			t.Fatalf("satisfied entry policy: %v %v", result, err)
		}
	})
}

func TestSharedImplementationEntryMissingPolicy(t *testing.T) {
	store := newFakeStore()
	current := seedTodo(store, "dependent")
	current.Status, current.ClaimedBy = StatusClaimed, "owner"
	store.seed(current)
	h := buildHandler(store, nullAuthorizer{}, &recordingAudit{})
	h.Process = implementationCompletionTarget{}
	_, err := h.Complete(context.Background(), current.ID, "implementation target", Actor{AgentID: "owner"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "policy unavailable") {
		t.Fatalf("missing entry policy admitted work: %v", err)
	}
	// Ordinary completion remains usable without the collaborator.
	h.Process = staticProcess{}
	if _, err := h.Complete(context.Background(), current.ID, "completed", Actor{AgentID: "owner"}); err != nil {
		t.Fatal(err)
	}
}
