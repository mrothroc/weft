package sqlite

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// assertDependencyCycleRejected links A->B (must succeed) then B->A (must be
// rejected with model.ErrInvalid), exercising a dependency store's transactional
// cycle detection. Shared by the release and task dependency cycle tests so the
// two otherwise-identical assertions live in one place.
func assertDependencyCycleRejected(t *testing.T, addDep func(from, to string) error, idA, idB string) {
	t.Helper()
	if err := addDep(idA, idB); err != nil {
		t.Fatalf("add dependency A->B: %v", err)
	}
	if err := addDep(idB, idA); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("add dependency B->A error = %v, want ErrInvalid", err)
	}
}

// nolint:dupl // Per-entity seed boilerplate (create project + two entities)
// mirrors the task-dependency cycle test; the shared assertion lives in
// assertDependencyCycleRejected. The remaining duplication is the entity setup,
// which differs by type/method and is clearer inline than behind more indirection.
func TestSQLiteStore_CreateReleaseDependencyRejectsCycle(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Release Dependency Cycle"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	releaseA, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "A"})
	if err != nil {
		t.Fatalf("CreateRelease A: %v", err)
	}
	releaseB, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "B"})
	if err != nil {
		t.Fatalf("CreateRelease B: %v", err)
	}

	assertDependencyCycleRejected(t, func(from, to string) error {
		_, depErr := store.CreateReleaseDependency(ctx, model.CreateReleaseDependency{ReleaseID: from, DependsOnReleaseID: to})
		return depErr
	}, releaseA.ID, releaseB.ID)
}
