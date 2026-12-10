package sqlitetest

import (
	"context"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// ForceTaskStatus rebuilds tasks, which child tables reference with ON DELETE
// CASCADE, so its rebuild must run on the connection where foreign keys are
// off. Every pooled connection opens with foreign_keys=ON; SetMaxIdleConns(0)
// makes the pool close each released connection, so any statement not pinned
// to one connection gets a fresh foreign_keys=ON one.
func TestForceTaskStatusRebuildRunsWhereForeignKeysAreOff(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "fk"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: a.ID, DependsOnTaskID: b.ID}); err != nil {
		t.Fatal(err)
	}
	store.DB().SetMaxIdleConns(0)

	ForceTaskStatus(t, store, a.ID, "in_progress", "agent")

	var deps, fk int
	if err := store.DB().QueryRow(`SELECT count(*) FROM task_dependencies`).Scan(&deps); err != nil {
		t.Fatal(err)
	}
	if deps != 1 {
		t.Fatalf("ForceTaskStatus cascade-deleted task_dependencies (%d rows left): its rebuild ran on a connection with foreign keys on", deps)
	}
	if err := store.DB().QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign keys after ForceTaskStatus = %d (%v), want 1", fk, err)
	}
}
