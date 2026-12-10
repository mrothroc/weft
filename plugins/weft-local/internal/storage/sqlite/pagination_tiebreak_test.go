package sqlite

import (
	"context"
	"sort"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TestListTasks_StablePaginationOnCreatedAtTie pins the deterministic secondary
// sort key on the paginated task list path. When several tasks share an
// identical created_at, `ORDER BY created_at DESC` alone leaves the relative
// order of the tied rows unspecified, so LIMIT/OFFSET pages can reorder,
// duplicate, or drop rows across page boundaries. The `id DESC` tiebreak anchors
// a total order on the immutable primary key, so successive calls and every page
// seam are stable.
//
// The rows are collapsed onto one identical created_at AFTER insertion, so the
// only thing that can produce a stable, id-descending order is the secondary
// sort key — insertion (rowid) order is ascending id, the inverse of the
// asserted order, which makes the pre-tiebreak behavior fail this test.
func TestListTasks_StablePaginationOnCreatedAtTie(t *testing.T) {
	ctx := context.Background()
	store := newTaskStoreForTest(t)

	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Tie Pagination"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	const n = 6
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "tied-task"})
		if err != nil {
			t.Fatalf("CreateTask[%d]: %v", i, err)
		}
		ids = append(ids, task.ID)
	}

	// Collapse every task onto one identical created_at so ordering can only be
	// resolved by the secondary key.
	tie := formatTime(time.Date(2026, 2, 2, 3, 4, 5, 0, time.UTC))
	if _, err := store.DB().ExecContext(ctx, `UPDATE tasks SET created_at = ?`, tie); err != nil {
		t.Fatalf("collapse created_at: %v", err)
	}

	// Expected total order: created_at ties broken by id DESC. SQLite compares
	// TEXT ids under the default BINARY collation, which matches Go's byte-wise
	// string comparison, so a reverse lexical sort reproduces `ORDER BY id DESC`.
	want := append([]string(nil), ids...)
	sort.Sort(sort.Reverse(sort.StringSlice(want)))

	full1 := listTaskIDsForTest(ctx, t, store, storage.TaskFilter{ProjectID: project.ID})
	full2 := listTaskIDsForTest(ctx, t, store, storage.TaskFilter{ProjectID: project.ID})

	if !equalStringSlice(full1, want) {
		t.Fatalf("ListTasks order = %v, want id-DESC tiebreak %v", full1, want)
	}
	if !equalStringSlice(full1, full2) {
		t.Fatalf("ListTasks not stable across identical calls: %v vs %v", full1, full2)
	}

	// Walk the result in pages of 1; the concatenation must equal the single
	// total order with no gaps, overlaps, or reordering at page seams.
	var paged []string
	const pageSize = 1
	for off := 0; off < n; off += pageSize {
		page := listTaskIDsForTest(ctx, t, store, storage.TaskFilter{ProjectID: project.ID, Limit: pageSize, Offset: off})
		paged = append(paged, page...)
	}
	if !equalStringSlice(paged, want) {
		t.Fatalf("paginated walk = %v, want %v", paged, want)
	}
}

func listTaskIDsForTest(ctx context.Context, t *testing.T, store *SQLiteStore, f storage.TaskFilter) []string {
	t.Helper()
	tasks, err := store.ListTasks(ctx, f)
	if err != nil {
		t.Fatalf("ListTasks(%+v): %v", f, err)
	}
	ids := make([]string, 0, len(tasks))
	for _, tk := range tasks {
		ids = append(ids, tk.ID)
	}
	return ids
}

func equalStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
