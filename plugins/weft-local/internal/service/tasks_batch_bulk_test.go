package service

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// countingPluginLifecycleStore mirrors the host test wrapper — counts
// per-row and bulk lifecycle calls so the test can assert that
// N storage commits are collapsed into one.
type countingPluginLifecycleStore struct {
	storage.TaskLifecycleStore
	bulk         storage.TaskBulkLifecycleStore
	perRowCalls  int
	bulkCalls    int
	bulkPatchSum int
}

func (c *countingPluginLifecycleStore) UpdateTaskLifecycle(ctx context.Context, id string, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	c.perRowCalls++
	return c.TaskLifecycleStore.UpdateTaskLifecycle(ctx, id, p)
}

func (c *countingPluginLifecycleStore) BulkUpdateTaskLifecycle(ctx context.Context, patches []storage.BulkTaskLifecyclePatch) (int, error) {
	c.bulkCalls++
	c.bulkPatchSum += len(patches)
	return c.bulk.BulkUpdateTaskLifecycle(ctx, patches)
}

// TestPluginBatchUpdate_UsesBulkLifecyclePath is the plugin mirror of
// the host TestBatchUpdate_UsesBulkLifecyclePath integration test.
// The bulk LifecycleApplier must demonstrably reduce N storage commits
// to 1 in both code paths.
func TestPluginBatchUpdate_UsesBulkLifecyclePath(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	counting := &countingPluginLifecycleStore{
		TaskLifecycleStore: store,
		bulk:               store,
	}
	svc.deps.Lifecycle.LifecycleStore = counting

	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	const N = 12
	for i := 0; i < N; i++ {
		task, err := svc.Create(ctx, model.CreateTask{
			ProjectID: projectID,
			Title:     "plugin bulk batch task",
		})
		if err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
		// Claim each task so claimed -> in_progress is legal.
		if _, err := svc.Claim(ctx, task.ID, "bulk-plugin-agent"); err != nil {
			t.Fatalf("Claim %d: %v", i, err)
		}
	}
	counting.perRowCalls = 0
	counting.bulkCalls = 0
	counting.bulkPatchSum = 0

	newStatus := model.TaskStatusInProgress
	affected, err := svc.BatchUpdate(ctx,
		model.BatchTaskFilter{ProjectID: projectID, Status: model.TaskStatusClaimed},
		model.BatchTaskUpdate{Status: &newStatus},
		false,
	)
	if err != nil {
		t.Fatalf("BatchUpdate: %v", err)
	}
	if affected != N {
		t.Errorf("affected = %d, want %d", affected, N)
	}
	if counting.bulkCalls != 1 {
		t.Errorf("bulkCalls = %d, want 1 (N+1 not collapsed)", counting.bulkCalls)
	}
	if counting.bulkPatchSum != N {
		t.Errorf("bulkPatchSum = %d, want %d", counting.bulkPatchSum, N)
	}
	if counting.perRowCalls != 0 {
		t.Errorf("perRowCalls = %d on the outer lifecycle store, want 0", counting.perRowCalls)
	}
}
