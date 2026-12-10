package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestUpdateDesign_ExpectedUpdatedAt(t *testing.T) {
	t.Run("stale ExpectedUpdatedAt returns ErrConflict", func(t *testing.T) {
		store := newProjectStoreForTest(t)
		ctx := context.Background()
		created := createPluginDesignOCCFixture(t, store)
		stale := created.UpdatedAt

		firstContent := "first writer"
		if _, err := store.UpdateDesign(ctx, created.ID, model.UpdateDesign{Content: &firstContent}); err != nil {
			t.Fatalf("first UpdateDesign: %v", err)
		}

		secondContent := "second writer"
		_, err := store.UpdateDesign(ctx, created.ID, model.UpdateDesign{
			Content:           &secondContent,
			ExpectedUpdatedAt: &stale,
		})
		if !errors.Is(err, model.ErrConflict) {
			t.Fatalf("stale ExpectedUpdatedAt error = %v, want ErrConflict", err)
		}
	})

	t.Run("matching ExpectedUpdatedAt succeeds and advances updated_at", func(t *testing.T) {
		store := newProjectStoreForTest(t)
		ctx := context.Background()
		created := createPluginDesignOCCFixture(t, store)
		expected := created.UpdatedAt
		time.Sleep(time.Millisecond)

		nextContent := "fresh writer"
		updated, err := store.UpdateDesign(ctx, created.ID, model.UpdateDesign{
			Content:           &nextContent,
			ExpectedUpdatedAt: &expected,
		})
		if err != nil {
			t.Fatalf("UpdateDesign with matching ExpectedUpdatedAt: %v", err)
		}
		if updated.Content != nextContent {
			t.Fatalf("updated content = %q, want %q", updated.Content, nextContent)
		}
		if !updated.UpdatedAt.After(created.UpdatedAt) {
			t.Fatalf("updated_at = %s, want after %s", updated.UpdatedAt, created.UpdatedAt)
		}
	})

	t.Run("nil ExpectedUpdatedAt keeps backward-compatible current-row OCC", func(t *testing.T) {
		store := newProjectStoreForTest(t)
		ctx := context.Background()
		created := createPluginDesignOCCFixture(t, store)

		firstContent := "first no-token writer"
		first, err := store.UpdateDesign(ctx, created.ID, model.UpdateDesign{Content: &firstContent})
		if err != nil {
			t.Fatalf("first no-token UpdateDesign: %v", err)
		}
		time.Sleep(time.Millisecond)

		secondContent := "second no-token writer"
		second, err := store.UpdateDesign(ctx, created.ID, model.UpdateDesign{Content: &secondContent})
		if err != nil {
			t.Fatalf("second no-token UpdateDesign: %v", err)
		}
		if second.Content != secondContent {
			t.Fatalf("updated content = %q, want %q", second.Content, secondContent)
		}
		if !second.UpdatedAt.After(first.UpdatedAt) {
			t.Fatalf("updated_at = %s, want after %s", second.UpdatedAt, first.UpdatedAt)
		}
	})
}

func createPluginDesignOCCFixture(t *testing.T, store *SQLiteStore) *model.Design {
	t.Helper()
	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Design OCC Project"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID,
		Title:     "Design OCC Task",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	created, err := store.CreateDesign(ctx, model.CreateDesign{
		TaskID:  task.ID,
		Content: "initial design",
	})
	if err != nil {
		t.Fatalf("CreateDesign: %v", err)
	}
	return created
}
