package escalation

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/internal/executor"
)

// ErrNotResolved is returned when attempting to resume an escalation that
// has not been resolved yet.
var ErrNotResolved = errors.New("escalation not resolved")

// DispatchFunc starts a fresh executor for the given task with an enriched
// quest context. It returns a channel of executor events.
type DispatchFunc func(ctx context.Context, taskID string, quest *executor.Quest) (<-chan executor.Event, error)

// Resumer connects escalation resolution to task re-dispatch. When an
// escalation is resolved, Resume re-hydrates the quest, injects the human's
// answer into the knowledge context, and dispatches a fresh executor.
type Resumer struct {
	store    *Store
	hydrator executor.Hydrator
	dispatch DispatchFunc
}

// NewResumer creates a Resumer wired to the given store, hydrator, and
// dispatch function.
func NewResumer(store *Store, hydrator executor.Hydrator, dispatch DispatchFunc) *Resumer {
	return &Resumer{
		store:    store,
		hydrator: hydrator,
		dispatch: dispatch,
	}
}

// Resume re-dispatches a task after its escalation has been resolved.
//
// Steps:
//  1. Load the escalation from the store (must exist and be resolved).
//  2. Re-hydrate the quest via the hydrator.
//  3. Inject the escalation answer into the quest's Knowledge as a neutral
//     context item with kind "escalation_answer".
//  4. Dispatch to a fresh executor with the enriched context.
//  5. Return the event channel from the new executor.
func (r *Resumer) Resume(ctx context.Context, escalationID string) (<-chan executor.Event, error) {
	// Step 1: Load and validate the escalation.
	esc, err := r.store.GetEscalation(ctx, escalationID)
	if err != nil {
		return nil, fmt.Errorf("loading escalation %s: %w", escalationID, err)
	}
	if esc.ResolvedAt == nil {
		return nil, fmt.Errorf("escalation %s: %w", escalationID, ErrNotResolved)
	}

	// Step 2: Re-hydrate the quest.
	quest, err := r.hydrator.Hydrate(ctx, map[string]any{"task_id": esc.TaskID})
	if err != nil {
		return nil, fmt.Errorf("hydrating task %s for escalation %s: %w", esc.TaskID, escalationID, err)
	}

	// Step 3: Inject the escalation answer into quest knowledge.
	answerDecision := knowledge.ContextItem{
		ID:      "escalation-" + escalationID,
		Kind:    "escalation_answer",
		Title:   esc.Question,
		Summary: esc.Answer,
	}
	quest.Context.Knowledge = append(quest.Context.Knowledge, answerDecision)

	// Step 4: Dispatch to a fresh executor.
	events, err := r.dispatch(ctx, esc.TaskID, quest)
	if err != nil {
		return nil, fmt.Errorf("dispatching task %s after escalation %s: %w", esc.TaskID, escalationID, err)
	}

	return events, nil
}
