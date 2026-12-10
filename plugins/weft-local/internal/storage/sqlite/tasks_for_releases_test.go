package sqlite

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSQLiteStore_CountReleaseTasksByStatus(t *testing.T) {
	ctx := t.Context()
	store := newTaskStoreForTest(t)
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Release counts"})
	if err != nil {
		t.Fatal(err)
	}
	release, _ := seedReleaseWithTasks(t, ctx, store, project.ID, "target", "first", "second")
	seedReleaseWithTasks(t, ctx, store, project.ID, "other", "unrelated")

	check := func(reader storage.TaskStore) error {
		counts, err := reader.CountReleaseTasksByStatus(ctx, release)
		if err != nil {
			return err
		}
		want := map[model.TaskStatus]int{model.TaskStatusTodo: 2}
		if !maps.Equal(counts, want) {
			return fmt.Errorf("counts = %v, want %v", counts, want)
		}
		return nil
	}
	if err := check(store); err != nil {
		t.Fatal(err)
	}
	if err := store.WithTx(ctx, func(tx storage.Store) error { return check(tx) }); err != nil {
		t.Fatal(err)
	}
}

// seedReleaseWithTasks creates a release under project and inserts one task per
// title bound to that release. It returns the release ID and the created task
// IDs in creation order.
func seedReleaseWithTasks(t *testing.T, ctx context.Context, store *SQLiteStore, projectID, releaseName string, titles ...string) (string, []string) {
	t.Helper()
	rel, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: projectID, Name: releaseName})
	if err != nil {
		t.Fatalf("CreateRelease %s: %v", releaseName, err)
	}
	ids := make([]string, 0, len(titles))
	for _, title := range titles {
		task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: projectID, ReleaseID: rel.ID, Title: title})
		if err != nil {
			t.Fatalf("CreateTask %s: %v", title, err)
		}
		ids = append(ids, task.ID)
	}
	return rel.ID, ids
}

func TestSQLiteStore_ListTasksForReleases_ReturnsUnionAcrossReleases(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Batch listing"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	relA, idsA := seedReleaseWithTasks(t, ctx, store, project.ID, "rel-a", "a1", "a2")
	relB, idsB := seedReleaseWithTasks(t, ctx, store, project.ID, "rel-b", "b1")
	// A third release whose tasks must NOT appear in the result.
	relC, _ := seedReleaseWithTasks(t, ctx, store, project.ID, "rel-c", "c1", "c2")

	got, err := store.ListTasksForReleases(ctx, []string{relA, relB})
	if err != nil {
		t.Fatalf("ListTasksForReleases: %v", err)
	}

	want := map[string]struct{}{}
	for _, id := range append(append([]string{}, idsA...), idsB...) {
		want[id] = struct{}{}
	}
	if len(got) != len(want) {
		t.Fatalf("got %d tasks, want %d", len(got), len(want))
	}
	for _, task := range got {
		if _, ok := want[task.ID]; !ok {
			t.Fatalf("unexpected task %s (release %s) in result", task.ID, task.ReleaseID)
		}
		if task.ReleaseID == relC {
			t.Fatalf("task from excluded release %s leaked into result", relC)
		}
	}
}

func TestSQLiteStore_ListTasksForReleases_DeduplicatesReleaseIDs(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Dedup"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	relA, idsA := seedReleaseWithTasks(t, ctx, store, project.ID, "rel-a", "a1", "a2")

	// Pass the same release ID twice — each task must appear exactly once.
	got, err := store.ListTasksForReleases(ctx, []string{relA, relA})
	if err != nil {
		t.Fatalf("ListTasksForReleases: %v", err)
	}
	if len(got) != len(idsA) {
		t.Fatalf("got %d tasks for duplicated release id, want %d (no duplicates)", len(got), len(idsA))
	}
}

func TestSQLiteStore_ListTasksForReleases_EmptyInput(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	got, err := store.ListTasksForReleases(ctx, nil)
	if err != nil {
		t.Fatalf("ListTasksForReleases(nil): %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d tasks for empty input, want 0", len(got))
	}
}

// TestSQLiteStore_ListTasksForReleases_ChunkBoundary exercises the IN-clause
// chunking by requesting more release IDs than taskReleaseChunk so the query
// is split across multiple statements and the results are concatenated.
func TestSQLiteStore_ListTasksForReleases_ChunkBoundary(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Chunking"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	const releaseCount = taskReleaseChunk + 5 // forces a second chunk
	releaseIDs := make([]string, 0, releaseCount)
	for i := 0; i < releaseCount; i++ {
		relID, _ := seedReleaseWithTasks(t, ctx, store, project.ID, fmt.Sprintf("rel-%d", i), "task")
		releaseIDs = append(releaseIDs, relID)
	}

	got, err := store.ListTasksForReleases(ctx, releaseIDs)
	if err != nil {
		t.Fatalf("ListTasksForReleases: %v", err)
	}
	if len(got) != releaseCount {
		t.Fatalf("got %d tasks across %d single-task releases, want %d", len(got), releaseCount, releaseCount)
	}
}
