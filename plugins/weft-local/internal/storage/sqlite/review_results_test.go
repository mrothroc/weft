package sqlite

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSQLiteStore_ListReviewResultsAppliesServerSideFilters(t *testing.T) {
	store := newTaskStoreForTest(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Review result filters"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	taskA, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "A"})
	if err != nil {
		t.Fatalf("CreateTask A: %v", err)
	}
	taskB, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "B"})
	if err != nil {
		t.Fatalf("CreateTask B: %v", err)
	}
	releaseA, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release-a"})
	if err != nil {
		t.Fatalf("CreateRelease A: %v", err)
	}
	releaseB, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release-b"})
	if err != nil {
		t.Fatalf("CreateRelease B: %v", err)
	}

	oldest := mustCreateReviewResultAt(t, store, model.CreateReviewResult{
		TaskID:       taskA.ID,
		ReleaseID:    releaseA.ID,
		ReviewType:   model.ReviewTypeDesign,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
	}, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	middle := mustCreateReviewResultAt(t, store, model.CreateReviewResult{
		TaskID:       taskA.ID,
		ReleaseID:    releaseA.ID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictNeedsRevision,
		FindingsJSON: `[]`,
	}, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	newest := mustCreateReviewResultAt(t, store, model.CreateReviewResult{
		TaskID:       taskB.ID,
		ReleaseID:    releaseB.ID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
	}, time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC))

	assertReviewResultIDs(t, store, storage.ReviewResultFilter{TaskID: taskA.ID}, []string{middle.ID, oldest.ID})
	assertReviewResultIDs(t, store, storage.ReviewResultFilter{ReleaseID: releaseA.ID}, []string{middle.ID, oldest.ID})
	assertReviewResultIDs(t, store, storage.ReviewResultFilter{ReviewType: model.ReviewTypeCode}, []string{newest.ID, middle.ID})
	assertReviewResultIDs(t, store, storage.ReviewResultFilter{Limit: 1}, []string{newest.ID})
	assertReviewResultIDs(t, store, storage.ReviewResultFilter{Limit: 1, Offset: 1}, []string{middle.ID})
}

func TestSQLiteStore_GetLatestReviewResultUsesServerSideLimitOne(t *testing.T) {
	store := newTaskStoreForTest(t)
	ctx := context.Background()

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Latest review result"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "reviewed task"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release"})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}

	older := mustCreateReviewResultAt(t, store, model.CreateReviewResult{
		TaskID:       task.ID,
		ReleaseID:    release.ID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictNeedsRevision,
		FindingsJSON: `[]`,
	}, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	newer := mustCreateReviewResultAt(t, store, model.CreateReviewResult{
		TaskID:       task.ID,
		ReleaseID:    release.ID,
		ReviewType:   model.ReviewTypeCode,
		Verdict:      model.ReviewVerdictApproved,
		FindingsJSON: `[]`,
	}, time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC))

	got, err := store.GetLatestReviewResult(ctx, release.ID, model.ReviewTypeCode)
	if err != nil {
		t.Fatalf("GetLatestReviewResult: %v", err)
	}
	if got == nil {
		t.Fatal("GetLatestReviewResult returned nil")
	}
	if got.ID != newer.ID {
		t.Fatalf("GetLatestReviewResult ID = %q, want newest %q; older was %q", got.ID, newer.ID, older.ID)
	}
}

func mustCreateReviewResultAt(t *testing.T, store *SQLiteStore, p model.CreateReviewResult, createdAt time.Time) *model.ReviewResult {
	t.Helper()
	result, err := store.CreateReviewResult(context.Background(), p)
	if err != nil {
		t.Fatalf("CreateReviewResult: %v", err)
	}
	stamp := createdAt.UTC().Format(time.RFC3339Nano)
	if _, err := store.db.Exec(
		`UPDATE review_results SET created_at = ?, reviewed_at = ? WHERE id = ?`,
		stamp,
		stamp,
		result.ID,
	); err != nil {
		t.Fatalf("stamp review result %s: %v", result.ID, err)
	}
	result.CreatedAt = createdAt.UTC()
	result.ReviewedAt = createdAt.UTC()
	return result
}

func assertReviewResultIDs(t *testing.T, store *SQLiteStore, filter storage.ReviewResultFilter, want []string) {
	t.Helper()
	got, err := store.ListReviewResults(context.Background(), filter)
	if err != nil {
		t.Fatalf("ListReviewResults(%+v): %v", filter, err)
	}
	if len(got) != len(want) {
		t.Fatalf("ListReviewResults(%+v) len = %d, want %d; got %+v", filter, len(got), len(want), got)
	}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("ListReviewResults(%+v)[%d].ID = %q, want %q", filter, i, got[i].ID, want[i])
		}
	}
}

func TestReleaseCodeLatestUsesAppendOrderDespiteClock(t *testing.T) {
	store := newTaskStoreForTest(t)
	ctx := context.Background()
	first, err := store.CreateReviewResult(ctx, model.CreateReviewResult{ReleaseID: "release", ReviewType: "code", Verdict: "approved", FindingsJSON: "[]"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE review_results SET created_at=? WHERE id=?", formatTime(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)), first.ID); err != nil {
		t.Fatal(err)
	}
	next, err := store.CreateReviewResult(ctx, model.CreateReviewResult{ReleaseID: "release", ReviewType: "code", Verdict: "escalate", FindingsJSON: "[]"})
	if err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []string{formatTime(time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)), formatTime(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))} {
		if _, err := store.db.Exec("UPDATE review_results SET created_at=? WHERE id=?", stamp, next.ID); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetLatestReviewResult(ctx, "release", "code")
		if err != nil || got.ID != next.ID {
			t.Fatalf("old approval resurrected by audit timestamps: %+v/%v", got, err)
		}
	}
}
