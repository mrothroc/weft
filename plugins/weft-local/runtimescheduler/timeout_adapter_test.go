package runtimescheduler

import (
	"context"
	"testing"
	"time"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"

	"wefthq.dev/weft/plugins/weft-local/storage"
)

type mockTaskStore struct {
	tasks []weftlocalmodel.Task
	err   error
}

func (m *mockTaskStore) ListTasks(_ context.Context, filter storage.TaskFilter) ([]weftlocalmodel.Task, error) {
	if m.err != nil {
		return nil, m.err
	}
	// Verify the filter was set correctly.
	if filter.Status != weftlocalmodel.TaskStatusClaimed {
		return nil, nil
	}
	if filter.ClaimedBefore == nil {
		return nil, nil
	}
	// Return tasks whose ClaimedAt is before the filter cutoff.
	var result []weftlocalmodel.Task
	for _, t := range m.tasks {
		if t.ClaimedAt != nil && t.ClaimedAt.Before(*filter.ClaimedBefore) {
			result = append(result, t)
		}
	}
	return result, nil
}

func TestStorageTaskLister_ListTimedOutTasks(t *testing.T) {
	old := time.Now().Add(-10 * time.Minute)
	recent := time.Now().Add(-1 * time.Minute)
	cutoff := time.Now().Add(-5 * time.Minute)

	store := &mockTaskStore{
		tasks: []weftlocalmodel.Task{
			{ID: "old-task", ClaimedAt: &old},
			{ID: "recent-task", ClaimedAt: &recent},
		},
	}

	lister := NewStorageTaskLister(store)
	ids, err := lister.ListTimedOutTasks(context.Background(), cutoff)
	if err != nil {
		t.Fatalf("ListTimedOutTasks: %v", err)
	}
	if len(ids) != 1 || ids[0] != "old-task" {
		t.Errorf("got %v, want [old-task]", ids)
	}
}

func TestStorageTaskLister_Empty(t *testing.T) {
	store := &mockTaskStore{tasks: nil}
	lister := NewStorageTaskLister(store)
	ids, err := lister.ListTimedOutTasks(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("ListTimedOutTasks: %v", err)
	}
	if len(ids) != 0 {
		t.Errorf("got %v, want empty", ids)
	}
}
