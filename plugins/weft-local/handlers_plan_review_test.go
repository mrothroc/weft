package weftlocal

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func TestLiveReleaseReview_MissingAcceptanceCriteriaFinding(t *testing.T) {
	p := testPlugin(t)

	projectID := liveID(t, liveCall(t, p, "projects", map[string]any{
		"action": "create",
		"name":   "plan-review-project",
	}))
	releaseID := liveID(t, liveCall(t, p, "releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "v1.0",
	}))

	liveCall(t, p, "tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Build walking skeleton",
	})
	liveCall(t, p, "tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"release_id": releaseID,
		"name":       "Add authentication",
	})

	raw := liveCall(t, p, "releases", map[string]any{
		"action": "review",
		"id":     releaseID,
	})
	var resp struct {
		Source   string `json:"source"`
		Findings []struct {
			Severity string `json:"severity"`
			Category string `json:"category"`
			Message  string `json:"message"`
		} `json:"findings"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal plan review: %v\nraw: %s", err, raw)
	}
	if resp.Source != "local" {
		t.Fatalf("source = %q, want local; raw: %s", resp.Source, raw)
	}
	for _, finding := range resp.Findings {
		if finding.Severity == "HIGH" &&
			finding.Category == "Task Definition" &&
			strings.Contains(finding.Message, "no acceptance criteria") {
			return
		}
	}
	t.Fatalf("missing HIGH Task Definition finding for missing AC; findings: %+v", resp.Findings)
}

func TestReleaseWSJFRostersPreserveRankAndReviewOrder(t *testing.T) {
	p := testPlugin(t)
	projectID := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Planning"}))
	releaseID := liveID(t, liveCall(t, p, "releases", map[string]any{"action": "create", "project_id": projectID, "name": "Release"}))
	one, four, three := 1, 4, 3
	makeTask := func(title string, score service.TaskWSJFEdit) string {
		t.Helper()
		task, err := p.services.entity.Tasks.Create(t.Context(), model.CreateTask{
			ProjectID: projectID, ReleaseID: releaseID, Title: title, AcceptanceCriteria: "verified",
		}, service.WithTaskWSJF(score))
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	high := makeTask("High", service.TaskWSJFEdit{UserValue: &four, TimeCriticality: &four, RiskReduction: &four, JobSize: &three, AgentID: "planner"})
	low := makeTask("Low", service.TaskWSJFEdit{UserValue: &one, TimeCriticality: &one, RiskReduction: &one, JobSize: &three, AgentID: "planner"})
	unscored := makeTask("Unscored", service.TaskWSJFEdit{})
	for _, action := range []string{"get", "review"} {
		raw := liveCall(t, p, "releases", map[string]any{"action": action, "release_id": releaseID})
		var result struct {
			TaskScores []struct {
				ID    string `json:"task_id"`
				Score string `json:"wsjf"`
				State string `json:"wsjf_status"`
			} `json:"task_scores"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		want := []string{high, low, unscored}
		if action == "review" {
			want = []string{unscored, low, high}
		}
		if len(result.TaskScores) != len(want) {
			t.Fatalf("%s score roster: %s", action, raw)
		}
		for i, id := range want {
			row := result.TaskScores[i]
			if row.ID != id || (id == high && row.Score != "4.00") || (id == unscored && row.State != "unscored") {
				t.Fatalf("%s score roster: %s", action, raw)
			}
		}
	}
}

func TestLiveReleaseReview_PlanningAdvisories(t *testing.T) {
	p := testPlugin(t)
	projectID := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Advisories"}))
	releaseID := liveID(t, liveCall(t, p, "releases", map[string]any{"action": "create", "project_id": projectID, "name": "Advisories", "labels": "train:advisories"}))
	create := func(title string, value, size int, ac string) string {
		t.Helper()
		args := map[string]any{
			"action": "create", "project_id": projectID, "release_id": releaseID,
			"name": title, "acceptance_criteria": ac, "description": "Defined work", "estimated_hours": 1,
		}
		if size != 0 {
			args["wsjf_user_value"], args["wsjf_time_criticality"], args["wsjf_risk_reduction"] = value, value, value
			args["wsjf_job_size"], args["agent_id"] = size, "planner"
		}
		return liveID(t, liveCall(t, p, "tasks", args))
	}
	high := create("High", 10, 3, "Verified")
	for range 17 {
		create("Unscored", 0, 0, "Verified")
	}
	low := create("Low", 4, 3, "Verified")
	check := func(t *testing.T, size, passed, async bool, order string) {
		t.Helper()
		raw := liveCall(t, p, "releases", map[string]any{"action": "review", "release_id": releaseID, "async": async})
		var response struct {
			Done       bool             `json:"done"`
			Passed     bool             `json:"passed"`
			Findings   []review.Finding `json:"findings"`
			TaskScores []struct {
				ID     string `json:"task_id"`
				Score  string `json:"wsjf"`
				Status string `json:"wsjf_status"`
			} `json:"task_scores"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		if response.Done != async {
			t.Errorf("done=%v, want %v", response.Done, async)
		}
		if response.Passed != passed {
			t.Errorf("passed=%v, want %v", response.Passed, passed)
		}
		findings := make(map[string][]review.Finding)
		for _, finding := range response.Findings {
			findings[finding.Category] = append(findings[finding.Category], finding)
		}
		for rule, want := range map[string]bool{"release_size_oversize": size, "wsjf_out_of_order": order != "", "wsjf_unscored": true} {
			found := findings[rule]
			if (len(found) == 1) != want || len(found) > 1 {
				t.Errorf("%s: got %v, want present=%v", rule, found, want)
			}
			for _, finding := range found {
				if finding.Severity != "INFO" || finding.ActionClass != "" {
					t.Errorf("%s is not advisory: %+v", rule, finding)
				}
			}
		}
		positions := make(map[string]int)
		var unscored []string
		for i, row := range response.TaskScores {
			positions[row.ID] = i
			if row.Status == "unscored" {
				unscored = append(unscored, row.ID)
			}
		}
		if positions[low] >= positions[high] {
			t.Fatalf("fixture must receive low before high: %s", raw)
		}
		if got := findings["wsjf_unscored"]; len(got) == 1 && !strings.HasSuffix(got[0].Message, strings.Join(unscored, ", ")) {
			t.Errorf("unscored roster differs from finding: %s", got[0].Message)
		}
		if got := findings["wsjf_out_of_order"]; len(got) == 1 && (got[0].TaskID != high || got[0].Message != order) {
			t.Errorf("unexpected inversion: %+v", got[0])
		}
		if got := findings["release_size_oversize"]; len(got) == 1 && got[0].Message != fmt.Sprintf("release has %d tasks. Aim for fewer than 20.", len(response.TaskScores)) {
			t.Errorf("unexpected size finding: %+v", got[0])
		}
	}
	order := fmt.Sprintf("task %s (WSJF 10.00) appears after task %s (WSJF 4.00) in the reviewed sequence", high, low)
	t.Run("nineteen", func(t *testing.T) { check(t, false, true, false, order) })
	create("Twentieth", 0, 0, "Verified")
	t.Run("twenty", func(t *testing.T) { check(t, true, true, true, order) })
	t.Run("train", func(t *testing.T) {
		raw := liveCall(t, p, "releases", map[string]any{"action": "review_train", "train_label": "advisories"})
		var response struct {
			Results []trainReviewEntry `json:"results"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		if len(response.Results) != 1 || !response.Results[0].CanTransition ||
			response.Results[0].BlockingFindings != 0 || response.Results[0].AdvisoryFindings != 4 {
			t.Fatalf("train did not count the four advisories: %s", raw)
		}
	})
	create("Blocking", 0, 0, "")
	t.Run("with_blocker", func(t *testing.T) { check(t, true, false, false, order) })
	t.Run("dependency_lookup_failed", func(t *testing.T) {
		rawStore := p.store
		p.store = &planEdgeFailureStore{Store: rawStore}
		t.Cleanup(func() { p.store = rawStore })
		check(t, true, false, false, "")
		raw := liveCall(t, p, "releases", map[string]any{"action": "review", "release_id": releaseID})
		if !strings.Contains(string(raw), "wsjf_order_unavailable") {
			t.Errorf("missing unavailable finding: %s", raw)
		}
		var response struct {
			CheckResults []review.StructuralCheck `json:"check_results"`
			Summary      string                   `json:"summary"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		if len(response.CheckResults) != 4 || !strings.Contains(response.Summary, "incomplete") {
			t.Fatalf("missing partial plan review report: %s", raw)
		}
		for _, check := range response.CheckResults {
			if check.Completed || check.Error == "" {
				t.Errorf("dependency-aware check did not disclose incomplete coverage: %+v", check)
			}
		}
	})
}
