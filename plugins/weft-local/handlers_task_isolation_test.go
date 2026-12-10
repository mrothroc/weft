package weftlocal

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/entityservice"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestTaskIsolationWireCompatibility(t *testing.T) {
	dir := t.TempDir()
	s, err := sqlite.New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	p := newLiveGuidancePlugin(t, WithStore(s))
	project := liveProjectID(t, p)
	bad := liveTaskID(t, p, project, "", "bad", false)
	good := liveTaskID(t, p, project, "", "good", false)
	var original string
	if err := s.DB().QueryRow("SELECT updated_at FROM tasks WHERE id = ?", bad).Scan(&original); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []struct {
		name, value string
		count, rows int
	}{
		{"positive", original, 0, 2},
		{"mutated", "2026-09-16 18:03:54", 1, 1},
		{"restored", original, 0, 2},
	} {
		t.Run(phase.name, func(t *testing.T) {
			if _, err := s.DB().Exec("UPDATE tasks SET updated_at = ? WHERE id = ?", phase.value, bad); err != nil {
				t.Fatal(err)
			}
			raw := liveCall(t, p, "tasks", map[string]any{"action": "list", "all_projects": true})
			var report struct {
				Count *int `json:"isolated_count"`
				Tasks []struct {
					ID       string `json:"task_id"`
					Column   string `json:"column"`
					Value    string `json:"value"`
					Expected string `json:"expected_format"`
				} `json:"isolated_tasks"`
				Recovery string `json:"recovery"`
			}
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if report.Count == nil || *report.Count != phase.count || len(report.Tasks) != phase.count {
				t.Fatalf("isolation report: %s", raw)
			}
			// Existing clients decode only the established items/pagination fields.
			var legacy mcp.PaginatedResult[model.Task]
			if err := json.Unmarshal(raw, &legacy); err != nil {
				t.Fatal(err)
			}
			if len(legacy.Items) != phase.rows || legacy.Pagination.Count != phase.rows {
				t.Fatalf("legacy consumer: %s", raw)
			}
			if phase.count == 0 {
				return
			}
			if legacy.Items[0].ID != good {
				t.Fatalf("wrong surviving row: %s", raw)
			}
			isolated := report.Tasks[0]
			if isolated.ID != bad || isolated.Column != "updated_at" || isolated.Value != phase.value || !strings.Contains(isolated.Expected, "9 fractional digits") || !strings.Contains(report.Recovery, "task-timestamp-isolation.md#recovery") {
				t.Fatalf("incomplete report: %s", raw)
			}
			control, ok := coreplugin.DecodeCLIControl(raw)
			if !ok || control.ExitCode != 0 || !strings.Contains(control.Stderr, "1 task(s) isolated") || !strings.Contains(control.Stderr, bad) || !strings.Contains(control.Stderr, report.Recovery) {
				t.Fatalf("CLI warning missing: %s", raw)
			}
			var cliLegacy mcp.PaginatedResult[model.Task]
			if err := json.Unmarshal([]byte(control.Stdout), &cliLegacy); err != nil {
				t.Fatal(err)
			}
			if len(cliLegacy.Items) != 1 || cliLegacy.Items[0].ID != good {
				t.Fatalf("CLI lost existing fields: %s", control.Stdout)
			}
			_, err := p.HandleRequest(context.Background(), "tasks", json.RawMessage(`{"action":"get","task_id":"`+bad+`"}`))
			if err == nil || !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), phase.value) {
				t.Fatalf("get swallowed detail: %v", err)
			}
			adapter := NewEntityProviderFromStore(p.store)
			records, err := adapter.List(context.Background(), entity.ListOp{Kind: entityservice.KindTask})
			if err == nil || len(records) != 1 {
				t.Fatalf("adapter lost partial records: %v, %v", records, err)
			}
		})
	}
}

func TestTaskIsolationPaginationAndAllCorrupt(t *testing.T) {
	dir := t.TempDir()
	s, err := sqlite.New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	p := newLiveGuidancePlugin(t, WithStore(s))
	project := liveProjectID(t, p)
	for _, title := range []string{"first", "second", "bad"} {
		liveTaskID(t, p, project, "", title, false)
	}
	if _, err := s.DB().Exec("UPDATE tasks SET created_at = '2026-09-16T18:03:54.1Z' WHERE title = 'bad'"); err != nil {
		t.Fatal(err)
	}
	for offset := 0; offset < 2; offset++ {
		raw := liveCall(t, p, "tasks", map[string]any{"action": "list", "all_projects": true, "limit": 1, "offset": offset})
		var response struct {
			mcp.PaginatedResult[model.Task]
			Count int `json:"isolated_count"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		if response.Count != 1 || len(response.Items) != 1 || response.Pagination.HasMore != (offset == 0) {
			t.Fatalf("bad page: %s", raw)
		}
	}
	if _, err := s.DB().Exec("UPDATE tasks SET updated_at = 'broken'"); err != nil {
		t.Fatal(err)
	}
	raw := liveCall(t, p, "tasks", map[string]any{"action": "list", "all_projects": true})
	var response struct {
		mcp.PaginatedResult[model.Task]
		Count int                          `json:"isolated_count"`
		Tasks []sqlite.TimestampParseError `json:"isolated_tasks"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.Items == nil || len(response.Items) != 0 || response.Count != 3 || len(response.Tasks) != 3 || response.Pagination.HasMore {
		t.Fatalf("all corrupt: %s", raw)
	}
	filtered := liveCall(t, p, "tasks", map[string]any{"action": "list", "project_id": "nonexistent"})
	if err := json.Unmarshal(filtered, &response); err != nil {
		t.Fatal(err)
	}
	if response.Count != 0 || len(response.Items) != 0 {
		t.Fatalf("filter leaked isolation: %s", filtered)
	}
}
