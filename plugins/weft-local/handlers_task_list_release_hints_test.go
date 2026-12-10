package weftlocal

import (
	"encoding/json"
	"slices"
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

func TestTasksListReviewHintUsesFullRelease(t *testing.T) {
	p := testPlugin(t)
	project := liveProjectID(t, p)
	release := liveReleaseID(t, p, project, "review-scope")
	first := createRankedReleaseTask(t, p, project, release, "First completed", 9)
	incomplete := createRankedReleaseTask(t, p, project, release, "Incomplete", 5)
	last := createRankedReleaseTask(t, p, project, release, "Last completed", 1)
	liveCall(t, p, "releases", map[string]any{"action": "update", "id": release, "status": "in_progress"})
	completeReleaseListTask(t, p, first)
	completeReleaseListTask(t, p, last)

	for _, tc := range []struct {
		name    string
		args    map[string]any
		wantIDs []string
		hasMore bool
	}{
		{"filtered", map[string]any{"status": "completed"}, []string{first, last}, false},
		{"nested_filter", map[string]any{"filter": map[string]any{"status": "completed"}}, []string{first, last}, false},
		{"offset", map[string]any{"limit": 1, "offset": 2}, []string{last}, false},
		{"has_more", map[string]any{"limit": 1}, []string{first}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := releaseListPage(t, p, project, release, tc.args, tc.wantIDs, tc.hasMore)
			requireNoGuidance(t, raw, "All tasks in release")
		})
	}

	completeReleaseListTask(t, p, incomplete)
	t.Run("all_complete", func(t *testing.T) {
		raw := releaseListPage(t, p, project, release, nil, []string{first, incomplete, last}, false)
		requireGuidanceContains(t, raw, "All tasks in release 'review-scope' are completed")
	})
	t.Run("all_complete_filtered", func(t *testing.T) {
		raw := releaseListPage(t, p, project, release, map[string]any{"priority": "high"}, []string{first}, false)
		requireGuidanceContains(t, raw, "All tasks in release 'review-scope' are completed")
	})
}

func TestTasksListPlannedHintUsesFullRelease(t *testing.T) {
	p := testPlugin(t)
	project := liveProjectID(t, p)
	release := liveReleaseID(t, p, project, "planned-scope")
	first := createRankedReleaseTask(t, p, project, release, "First pending", 9)
	active := createRankedReleaseTask(t, p, project, release, "Started", 5)
	last := createRankedReleaseTask(t, p, project, release, "Last pending", 1)

	t.Run("no_active_work", func(t *testing.T) {
		raw := releaseListPage(t, p, project, release, nil, []string{first, active, last}, false)
		requireNoGuidance(t, raw)
	})
	liveCall(t, p, "tasks", map[string]any{
		"action": "claim", "task_id": active, "agent_id": "owner",
		"claim_waiver_approved_by": "operator", "claim_waiver_reason": "exercise the planned-release hint",
	})

	for _, tc := range []struct {
		name    string
		args    map[string]any
		wantIDs []string
		hasMore bool
	}{
		{"unfiltered", nil, []string{first, active, last}, false},
		{"filtered", map[string]any{"status": "todo"}, []string{first, last}, false},
		{"offset", map[string]any{"limit": 1, "offset": 2}, []string{last}, false},
		{"has_more", map[string]any{"limit": 1}, []string{first}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := releaseListPage(t, p, project, release, tc.args, tc.wantIDs, tc.hasMore)
			// The returned rows can hide the only task that has started.
			if got := livePatternGuidance(t, raw).Guidance; got == "" {
				t.Fatal("missing planned-release guidance for work outside the page")
			}
			requireGuidanceContains(t, raw, "Release 'planned-scope' is still 'planned' but has active tasks")
		})
	}
}

func createRankedReleaseTask(t *testing.T, p *Plugin, project, release, title string, value int) string {
	t.Helper()
	priority := "medium"
	if value == 9 {
		priority = "high"
	}
	return liveID(t, liveCall(t, p, "tasks", map[string]any{
		"action": "create", "project_id": project, "release_id": release, "name": title, "priority": priority,
		"agent_id": "planner", "wsjf_user_value": value, "wsjf_time_criticality": 1,
		"wsjf_risk_reduction": 1, "wsjf_job_size": 1,
	}))
}

func completeReleaseListTask(t *testing.T, p *Plugin, id string) {
	t.Helper()
	liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "owner"})
	liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": id, "status": "in_progress"})
	liveCall(t, p, "tasks", map[string]any{"action": "complete", "task_id": id, "agent_id": "owner", "summary": "done"})
}

func releaseListPage(t *testing.T, p *Plugin, project, release string, extra map[string]any, wantIDs []string, hasMore bool) json.RawMessage {
	t.Helper()
	args := map[string]any{"action": "list", "project_id": project, "release_id": release, "order_by": "wsjf"}
	for name, value := range extra {
		args[name] = value
	}
	raw := liveCall(t, p, "tasks", args)
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Pagination mcp.PaginationInfo `json:"pagination"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(page.Items))
	for _, task := range page.Items {
		ids = append(ids, task.ID)
	}
	if !slices.Equal(ids, wantIDs) || page.Pagination.HasMore != hasMore {
		t.Fatalf("page IDs = %v, has_more = %v; want %v, %v", ids, page.Pagination.HasMore, wantIDs, hasMore)
	}
	return raw
}
