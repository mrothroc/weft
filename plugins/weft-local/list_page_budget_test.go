package weftlocal

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestListPageBudgetDefault(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows int
		size int
	}{
		{name: "short_page", rows: 5, size: 2 << 20},
		{name: "single_row_refusal", rows: 1, size: 9 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, store := newKnowledgePagingPlugin(t)
			project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "Budget fixture"})
			if err != nil {
				t.Fatal(err)
			}
			description := strings.Repeat("x", tc.size)
			for range tc.rows {
				if _, err := store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "Budget probe", Description: description}); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{
				"action": "list", "project_id": project.ID, "limit": 10,
			}))
			if tc.rows == 1 {
				var refusal *ProtocolError
				if !errors.As(err, &refusal) || refusal.Code != "FRAME_TOO_LARGE" {
					t.Fatalf("oversized single row: got %d success bytes and error %v, want FRAME_TOO_LARGE", len(raw), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) > 8<<20 {
				t.Fatalf("public task page encoded %d bytes, want at most %d", len(raw), 8<<20)
			}
			var page probePaginatedItems
			if err := json.Unmarshal(raw, &page); err != nil {
				t.Fatal(err)
			}
			if !page.Pagination.HasMore || page.Pagination.Count != len(page.Items) || len(page.Items) == 0 || len(page.Items) >= tc.rows {
				t.Fatalf("wrong short-page continuation: %+v", page.Pagination)
			}
		})
	}
}

func TestListPageBudgetCountsDecoratedResult(t *testing.T) {
	p, store := newKnowledgePagingPlugin(t)
	project := liveProjectID(t, p)
	body := strings.Repeat("é<\"\n", 80)
	for _, title := range []string{"first", "second", "broken"} {
		if _, err := store.CreateTask(t.Context(), model.CreateTask{ProjectID: project, Title: title, Description: body}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(t.Context(), "UPDATE tasks SET created_at = ? WHERE title = ?", "broken", "broken"); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"action": "list", "project_id": project, "limit": 8}
	full := liveCall(t, p, "tasks", args)
	WithListPageBudget(len(full))(p)
	if exact := liveCall(t, p, "tasks", args); !bytes.Equal(full, exact) {
		t.Fatalf("exact-fit result changed: got %d bytes, want %d bytes", len(exact), len(full))
	}

	budget := len(full) - 1
	WithListPageBudget(budget)(p)
	short := liveCall(t, p, "tasks", args)
	if len(short) > budget {
		t.Fatalf("decorated page encoded %d bytes, want at most %d", len(short), budget)
	}
	control, ok := coreplugin.DecodeCLIControl(short)
	if !ok || !strings.Contains(control.Stderr, "1 task(s) isolated") {
		t.Fatal("isolation evidence missing from CLI control")
	}
	for _, raw := range [][]byte{short, []byte(control.Stdout)} {
		var page probePaginatedItems
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Pagination.Count != 1 || !page.Pagination.HasMore {
			t.Fatalf("decorated continuation: %+v with %d rows", page.Pagination, len(page.Items))
		}
	}
}

func TestListPageBudgetRecomputesReleaseGuidance(t *testing.T) {
	p := testPlugin(t)
	project := liveProjectID(t, p)
	release := liveReleaseID(t, p, project, "paging-review")
	first := createRankedReleaseTask(t, p, project, release, "First", 9)
	second := createRankedReleaseTask(t, p, project, release, "Second", 1)
	liveCall(t, p, "releases", map[string]any{"action": "update", "id": release, "status": "in_progress"})
	for _, id := range []string{first, second} {
		liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": id,
			"update_fields": map[string]any{"description": strings.Repeat("x", 1600)}})
		completeReleaseListTask(t, p, id)
	}
	full := releaseListPage(t, p, project, release, nil, []string{first, second}, false)
	requireGuidanceContains(t, full, "All tasks in release 'paging-review' are completed")

	finalControl := releaseListPage(t, p, project, release, map[string]any{"offset": 1}, []string{second}, false)
	WithListPageBudget(len(finalControl) + 128)(p)
	short := releaseListPage(t, p, project, release, nil, []string{first}, true)
	requireNoGuidance(t, short, "All tasks in release")
	final := releaseListPage(t, p, project, release, map[string]any{"offset": 1}, []string{second}, false)
	requireGuidanceContains(t, final, "All tasks in release 'paging-review' are completed")
}
