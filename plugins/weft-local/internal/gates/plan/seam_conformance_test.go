package plan

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

type seamConformanceT struct{ *testing.T }

func (t seamConformanceT) Run(name string, f func(plangate.ConformanceT)) bool {
	return t.T.Run(name, func(st *testing.T) { f(seamConformanceT{st}) })
}

func TestWeftLocalPlanSeamConformance(t *testing.T) {
	// Each evaluator receives only the graph. The verdicts observed across
	// the entire table must include both approved and independently blocked plans.
	dispositions := make(map[string]bool)
	newRuleDispositions := make(map[plangate.RuleID]map[string]bool)
	plangate.RunConformance(seamConformanceT{t}, func(graph plangate.Graph) []plangate.Finding {
		input := localPlanInput(graph)
		projected := seamGraph(input)
		for i, task := range graph.Tasks {
			if got := projected.Tasks[i]; got.ID != task.ID || got.Title != task.Title {
				t.Errorf("task title round-trip = (%s, %q), want (%s, %q)", got.ID, got.Title, task.ID, task.Title)
			}
		}
		result, baseline := evaluateSeamPipelines(t, input)
		dispositions[result.Disposition] = true
		// The contract compares the structured subjects before projection.
		// The local pipeline must preserve each finding's text and primary task.
		shared := plangate.Evaluate(projected)
		var existing, local []review.Finding
		for _, item := range result.Findings {
			if item.RuleID == "" {
				existing = append(existing, item)
			} else {
				local = append(local, item)
			}
		}
		if len(local) != len(shared) {
			t.Errorf("local seam findings = %v, want %d findings", local, len(shared))
			return shared
		}
		for i, item := range local {
			finding := &shared[i]
			var primary string
			switch finding.RuleID {
			case plangate.RuleUntrackedPrerequisite, plangate.RuleCapstoneOrphan, plangate.RuleInvalidAnnotation,
				plangate.RuleExternalPrerequisiteUntracked, plangate.RuleCrossReleaseDependencyMissing,
				plangate.RulePrerequisiteTaskMissing, plangate.RuleStaleMembershipText:
				primary = finding.SubjectTaskIDs[0]
			case plangate.RuleIntegrationUnwired:
				primary = finding.SubjectTaskIDs[0]
				if item.Category != "Dependencies" || item.ActionClass != "" {
					t.Errorf("%s has unexpected category or action: %+v", finding.RuleID, item)
				}
			}
			if item.TaskID != primary {
				t.Errorf("%s task ID = %q, want %q", finding.RuleID, item.TaskID, primary)
			}
			for _, subject := range finding.SubjectTaskIDs {
				if !strings.Contains(item.Message, subject) {
					t.Errorf("%s message %q omitted subject %s", finding.RuleID, item.Message, subject)
				}
			}
			finding.RuleID = plangate.RuleID(item.RuleID)
			finding.Severity = plangate.Severity(item.Severity)
			finding.Source = item.Source
			finding.Blocking = review.IsBlockingFinding(item.Severity, item.ActionClass)
			finding.Message = item.Message
			finding.Recommendation = item.RecommendationText()
		}
		if result.Score != baseline.Score || result.Disposition != baseline.Disposition ||
			result.UnableToEvaluate != baseline.UnableToEvaluate ||
			!reflect.DeepEqual(result.Unevaluated, baseline.Unevaluated) ||
			!reflect.DeepEqual(result.UnknownSeverities, baseline.UnknownSeverities) ||
			!reflect.DeepEqual(existing, append([]review.Finding(nil), baseline.Findings...)) {
			t.Errorf("seam changed the baseline plan disposition, score, coverage or findings: with=%+v without=%+v", result, baseline)
		}
		if graph.ReleaseID != "" {
			input.releaseSeamEvidence = plangate.Graph{}
			legacy, _ := evaluateSeamPipelines(t, input)
			checkReleaseSeamNeutrality(t, result, legacy)
			for _, finding := range local {
				id := plangate.RuleID(finding.RuleID)
				if newRuleDispositions[id] == nil {
					newRuleDispositions[id] = make(map[string]bool)
				}
				newRuleDispositions[id][result.Disposition] = true
			}
		}
		return shared
	})
	if !dispositions[review.DispositionApproved] || !dispositions[review.DispositionNeedsRevision] {
		t.Fatalf("conformance exercised dispositions %v", dispositions)
	}
	for _, id := range []plangate.RuleID{plangate.RuleCrossReleaseDependencyMissing, plangate.RuleStaleMembershipText, plangate.RuleIntegrationUnwired} {
		got := newRuleDispositions[id]
		if !got[review.DispositionApproved] || !got[review.DispositionNeedsRevision] {
			t.Errorf("%s exercised dispositions %v", id, got)
		}
	}
}

func TestIntegrationConformanceVerdicts(t *testing.T) {
	cases := plangate.Cases()
	for _, tc := range []struct{ id, disposition string }{
		{"integration_keyword_false_pass", review.DispositionApproved},
		{"integration_independent_blocker", review.DispositionNeedsRevision},
	} {
		t.Run(tc.id, func(t *testing.T) {
			index := slices.IndexFunc(cases, func(c plangate.Case) bool { return c.ID == tc.id })
			if index < 0 {
				t.Fatal("missing conformance case")
			}
			result, baseline := evaluateSeamPipelines(t, localPlanInput(cases[index].Graph))
			if result.Disposition != tc.disposition || baseline.Disposition != tc.disposition {
				t.Fatalf("disposition with seam = %s, without seam = %s, want %s",
					result.Disposition, baseline.Disposition, tc.disposition)
			}
			t.Logf("disposition with and without seam = %s", tc.disposition)
		})
	}
}

func checkReleaseSeamNeutrality(t *testing.T, result, legacy *review.ReviewResult) {
	t.Helper()
	var prior []review.Finding
	for _, item := range result.Findings {
		switch plangate.RuleID(item.RuleID) {
		case plangate.RuleExternalPrerequisiteUntracked, plangate.RuleCrossReleaseDependencyMissing,
			plangate.RulePrerequisiteTaskMissing, plangate.RuleCrossReleaseUnavailable, plangate.RuleStaleMembershipText,
			plangate.RuleIntegrationUnwired:
			continue
		}
		prior = append(prior, item)
	}
	if result.Score != legacy.Score || result.Disposition != legacy.Disposition ||
		result.UnableToEvaluate != legacy.UnableToEvaluate ||
		!reflect.DeepEqual(result.Unevaluated, legacy.Unevaluated) ||
		!reflect.DeepEqual(result.UnknownSeverities, legacy.UnknownSeverities) ||
		!reflect.DeepEqual(prior, append([]review.Finding(nil), legacy.Findings...)) {
		t.Errorf("release-scoped seams changed prior plan results: with=%+v without=%+v", result, legacy)
	}
}

func localPlanInput(graph plangate.Graph) PlanInput {
	input := PlanInput{DependencyLookupFailed: !graph.EdgesKnown}
	for _, task := range graph.Tasks {
		status := StatusCompleted
		if task.Plannable {
			status = "todo"
		}
		input.Tasks = append(input.Tasks, PlanTask{
			ID: task.ID, Title: task.Title, Description: task.Description,
			AcceptanceCriteria: task.AcceptanceCriteria, EstimatedHours: 1,
			DependsOn: task.DependsOn, Status: status,
		})
	}
	graph.Tasks = nil
	graph.EdgesKnown = false
	input.releaseSeamEvidence = graph
	return input
}

func evaluateSeamPipelines(t *testing.T, input PlanInput) (*review.ReviewResult, *review.ReviewResult) {
	t.Helper()
	gates := ReleaseReviewGates()
	var existing []review.Gate[PlanInput]
	for _, gate := range gates {
		if _, seam := gate.(SeamGate); !seam {
			existing = append(existing, gate)
		}
	}
	result, err := review.NewPipeline("local", PlanDimensions, AdvisoryBudgetForInput(input), gates...).Run(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := review.NewPipeline("local", PlanDimensions, AdvisoryBudgetForInput(input), existing...).Run(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	return result, baseline
}

func TestSeamIgnoresTitle(t *testing.T) {
	for _, tc := range []struct{ name, title string }{
		{"capstone_named_unmarked", "Release capstone"},
		{"annotations_title_ignored", "[[plan-role: capstone]] [[requires: 3]]"},
		{"membership_title_ignored", "Backlog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := PlanInput{Tasks: []PlanTask{
				{ID: "1", Title: tc.title, Description: "Work", AcceptanceCriteria: "Verified", DependsOn: []string{"2"}},
				{ID: "2", Title: "Prerequisite"},
				{ID: "3", Title: "Other task"},
			}}
			input.releaseSeamEvidence.ReleaseID = "r"
			got, err := (SeamGate{}).Check(context.Background(), input)
			if err != nil || len(got) != 0 {
				t.Fatalf("title produced seam findings %v, err = %v", got, err)
			}
		})
	}
}

func TestSeamPlannableProjection(t *testing.T) {
	for _, status := range []string{StatusClaimed, StatusInProgress, StatusCompleted, StatusCancelled, StatusBlocked, "todo", "future-status"} {
		t.Run(status, func(t *testing.T) {
			input := PlanInput{Tasks: []PlanTask{{ID: "1", Status: "todo"}, {ID: "2", Status: status}}}
			got, err := (SeamGate{}).Check(t.Context(), input)
			want := 0
			if status == "todo" || status == "future-status" {
				want = 1
			}
			if err != nil || len(got) != want {
				t.Fatalf("status %s produced %v, err = %v, want %d findings", status, got, err, want)
			}
		})
	}
}
