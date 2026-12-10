package tasks

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// fakeStore is a transactional in-memory TaskStore used by parity tests.
// It enforces ExpectedUpdatedAt OCC and stores the tri-state pointer
// semantics correctly. Two store-mode flags simulate the two backends'
// realities:
//
//   - simulateClaimedByDrop: when true, UpdateLifecycle silently drops the
//     ClaimedBy update (cloud's pre-spike behavior when an old code path
//     forgot to forward it). Used to prove the equivalence test catches
//     the bug.
//
//   - simulateEventualConsistency: when true, GetTask returns the row from
//     the PREVIOUS write (one-write lag). Used to prove OCC handles the
//     cloud-mode race.
type fakeStore struct {
	mu                          sync.Mutex
	rows                        map[string]*fakeRow
	simulateClaimedByDrop       bool
	simulateEventualConsistency bool
	previousRows                map[string]*fakeRow // shadow snapshot for eventual-consistency simulation
	history                     []LifecyclePatch
}

type fakeRow struct {
	task Task
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		rows:         make(map[string]*fakeRow),
		previousRows: make(map[string]*fakeRow),
	}
}

func (s *fakeStore) seed(t Task) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clone := t
	s.rows[t.ID] = &fakeRow{task: clone}
	s.previousRows[t.ID] = &fakeRow{task: clone}
}

func (s *fakeStore) GetTask(ctx context.Context, id string) (*Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source := s.rows
	if s.simulateEventualConsistency {
		source = s.previousRows
	}
	row, ok := source[id]
	if !ok {
		return nil, fmt.Errorf("get task %s: %w", id, ErrNotFound)
	}
	out := row.task
	return &out, nil
}

func (s *fakeStore) UpdateLifecycle(ctx context.Context, id string, p LifecyclePatch) (*Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateLifecycleLocked(id, p)
}

func (s *fakeStore) UpdateLifecycleWithAudit(_ context.Context, id string, p LifecyclePatch) (*Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !p.WriteStatusHistory || p.ChangeReason == nil || p.ChangedBy == "" {
		return nil, ErrInvalid
	}
	updated, err := s.updateLifecycleLocked(id, p)
	if err != nil {
		return nil, err
	}
	s.history = append(s.history, p)
	if p.StatusHistoryRecorded != nil {
		*p.StatusHistoryRecorded = true
	}
	return updated, nil
}

func (s *fakeStore) updateLifecycleLocked(id string, p LifecyclePatch) (*Task, error) {
	row, ok := s.rows[id]
	if !ok {
		return nil, fmt.Errorf("update lifecycle %s: %w", id, ErrNotFound)
	}

	// OCC check
	if p.ExpectedUpdatedAt != nil && !row.task.UpdatedAt.Equal(*p.ExpectedUpdatedAt) {
		return nil, fmt.Errorf("optimistic concurrency: %w", ErrConflict)
	}

	// snapshot previous for eventual-consistency simulation BEFORE we apply
	prev := row.task
	s.previousRows[id] = &fakeRow{task: prev}

	if p.Status != nil {
		row.task.Status = *p.Status
	}
	if p.ClaimedBy != nil && !s.simulateClaimedByDrop {
		row.task.ClaimedBy = *p.ClaimedBy
	}
	if p.AssignedTo != nil {
		row.task.AssignedTo = *p.AssignedTo
	}
	if p.ClaimedAt.Set {
		row.task.ClaimedAt = p.ClaimedAt.Value
	}
	if p.CompletedAt.Set {
		row.task.CompletedAt = p.CompletedAt.Value
	}
	// bump updated_at — caller controls Now via the handler.
	row.task.UpdatedAt = time.Now()

	out := row.task
	return &out, nil
}
