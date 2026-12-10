package service_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// newReleaseDepsTestEnv creates a real SQLite store and service for testing.
// It also creates a project and two releases for dependency tests.
func newReleaseDepsTestEnv(t *testing.T) (*service.ReleaseDependencyService, string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	p, err := store.CreateProject(ctx, model.CreateProject{Name: "Test Project"})
	if err != nil {
		t.Fatalf("creating project: %v", err)
	}
	relA, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: p.ID, Name: "v1.0"})
	if err != nil {
		t.Fatalf("creating release A: %v", err)
	}
	relB, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: p.ID, Name: "v2.0"})
	if err != nil {
		t.Fatalf("creating release B: %v", err)
	}

	svc := service.NewReleaseDependencyService(store)
	return svc, relA.ID, relB.ID
}

// newReleaseDepsTestEnvWithThree creates a test env with three releases.
func newReleaseDepsTestEnvWithThree(t *testing.T) (*service.ReleaseDependencyService, string, string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	p, err := store.CreateProject(ctx, model.CreateProject{Name: "Test Project"})
	if err != nil {
		t.Fatalf("creating project: %v", err)
	}
	relA, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: p.ID, Name: "v1.0"})
	if err != nil {
		t.Fatalf("creating release A: %v", err)
	}
	relB, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: p.ID, Name: "v2.0"})
	if err != nil {
		t.Fatalf("creating release B: %v", err)
	}
	relC, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: p.ID, Name: "v3.0"})
	if err != nil {
		t.Fatalf("creating release C: %v", err)
	}

	svc := service.NewReleaseDependencyService(store)
	return svc, relA.ID, relB.ID, relC.ID
}

func TestReleaseDeps_AddDependencySuccess(t *testing.T) {
	svc, relA, relB := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	dep, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relB,
	})
	if err != nil {
		t.Fatalf("AddDependency: %v", err)
	}
	if dep.ID == "" {
		t.Error("expected non-empty dependency ID")
	}
	if dep.ReleaseID != relA {
		t.Errorf("ReleaseID: got %q, want %q", dep.ReleaseID, relA)
	}
	if dep.DependsOnReleaseID != relB {
		t.Errorf("DependsOnReleaseID: got %q, want %q", dep.DependsOnReleaseID, relB)
	}
	if dep.CreatedAt.IsZero() {
		t.Error("CreatedAt should not be zero")
	}
}

func TestReleaseDeps_AddDependencyEmptyReleaseID(t *testing.T) {
	svc, _, relB := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	_, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          "",
		DependsOnReleaseID: relB,
	})
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestReleaseDeps_AddDependencyEmptyDependsOn(t *testing.T) {
	svc, relA, _ := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	_, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: "",
	})
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestReleaseDeps_AddDependencySelfLoop(t *testing.T) {
	svc, relA, _ := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	_, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relA,
	})
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid for self-dependency, got: %v", err)
	}
}

func TestReleaseDeps_AddDependencyCycleDetected(t *testing.T) {
	svc, relA, relB, relC := newReleaseDepsTestEnvWithThree(t)
	ctx := context.Background()

	// A -> B
	_, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relB,
	})
	if err != nil {
		t.Fatalf("AddDependency A->B: %v", err)
	}

	// B -> C
	_, err = svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relB,
		DependsOnReleaseID: relC,
	})
	if err != nil {
		t.Fatalf("AddDependency B->C: %v", err)
	}

	// C -> A would create a cycle
	_, err = svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relC,
		DependsOnReleaseID: relA,
	})
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid for cycle, got: %v", err)
	}
}

func TestReleaseDeps_AddDependencyDuplicate(t *testing.T) {
	svc, relA, relB := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	_, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relB,
	})
	if err != nil {
		t.Fatalf("first AddDependency: %v", err)
	}

	_, err = svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relB,
	})
	if !errors.Is(err, model.ErrConflict) {
		t.Errorf("expected ErrConflict for duplicate, got: %v", err)
	}
}

func TestReleaseDeps_AddDependencyFKViolation(t *testing.T) {
	svc, relA, _ := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	_, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: "nonexistent",
	})
	if !errors.Is(err, model.ErrNotFound) {
		t.Errorf("expected ErrNotFound for nonexistent release, got: %v", err)
	}
}

func TestReleaseDeps_RemoveDependencySuccess(t *testing.T) {
	svc, relA, relB := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	dep, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relB,
	})
	if err != nil {
		t.Fatalf("AddDependency: %v", err)
	}

	err = svc.RemoveDependency(ctx, dep.ID)
	if err != nil {
		t.Fatalf("RemoveDependency: %v", err)
	}

	// Verify it's gone.
	deps, err := svc.ListDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: relA})
	if err != nil {
		t.Fatalf("ListDependencies: %v", err)
	}
	if len(deps) != 0 {
		t.Errorf("expected 0 dependencies after remove, got %d", len(deps))
	}
}

func TestReleaseDeps_RemoveDependencyEmptyID(t *testing.T) {
	svc, _, _ := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	err := svc.RemoveDependency(ctx, "")
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid for empty ID, got: %v", err)
	}
}

func TestReleaseDeps_RemoveDependencyNonexistent(t *testing.T) {
	svc, _, _ := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	err := svc.RemoveDependency(ctx, "nonexistent")
	if !errors.Is(err, model.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got: %v", err)
	}
}

func TestReleaseDeps_ListDependenciesByReleaseID(t *testing.T) {
	svc, relA, relB, relC := newReleaseDepsTestEnvWithThree(t)
	ctx := context.Background()

	// A -> B, A -> C
	_, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relB,
	})
	if err != nil {
		t.Fatalf("AddDependency A->B: %v", err)
	}
	_, err = svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relC,
	})
	if err != nil {
		t.Fatalf("AddDependency A->C: %v", err)
	}

	deps, err := svc.ListDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: relA})
	if err != nil {
		t.Fatalf("ListDependencies: %v", err)
	}
	if len(deps) != 2 {
		t.Errorf("expected 2 dependencies for A, got %d", len(deps))
	}
}

func TestReleaseDeps_ListDependenciesByDependsOn(t *testing.T) {
	svc, relA, relB, relC := newReleaseDepsTestEnvWithThree(t)
	ctx := context.Background()

	// A -> C, B -> C (both depend on C)
	_, err := svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relA,
		DependsOnReleaseID: relC,
	})
	if err != nil {
		t.Fatalf("AddDependency A->C: %v", err)
	}
	_, err = svc.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          relB,
		DependsOnReleaseID: relC,
	})
	if err != nil {
		t.Fatalf("AddDependency B->C: %v", err)
	}

	deps, err := svc.ListDependencies(ctx, storage.ReleaseDependencyFilter{DependsOnReleaseID: relC})
	if err != nil {
		t.Fatalf("ListDependencies: %v", err)
	}
	if len(deps) != 2 {
		t.Errorf("expected 2 dependencies on C, got %d", len(deps))
	}
}

func TestReleaseDeps_ListDependenciesEmpty(t *testing.T) {
	svc, _, _ := newReleaseDepsTestEnv(t)
	ctx := context.Background()

	deps, err := svc.ListDependencies(ctx, storage.ReleaseDependencyFilter{})
	if err != nil {
		t.Fatalf("ListDependencies: %v", err)
	}
	if deps == nil {
		t.Fatal("expected non-nil empty slice")
	}
	if len(deps) != 0 {
		t.Errorf("expected 0 dependencies, got %d", len(deps))
	}
}
