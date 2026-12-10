package plan

import (
	"context"
	"fmt"
	"strings"
	"testing"

	model "wefthq.dev/weft/plugins/weft-local/internal/model"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

type planReviewCorpusCase struct {
	name              string
	tasks             []PlanTask
	dependencies      map[string][]string
	syntheticFindings []gate.Finding
	wantDisposition   string
	wantScoreMin      float64
	wantScoreMax      float64
	wantFindingCount  int
	wantFindings      []planReviewFindingExpectation
	forbidFindings    []planReviewFindingExpectation
}

type planReviewFindingExpectation struct {
	severity        string
	category        string
	messageContains string
	count           int
}

type syntheticPlanReviewGate struct {
	findings []gate.Finding
}

func (g syntheticPlanReviewGate) Name() string {
	return "plan-review-corpus-synthetic"
}

func (g syntheticPlanReviewGate) Check(context.Context, PlanInput) ([]gate.Finding, error) {
	return append([]gate.Finding(nil), g.findings...), nil
}

func TestPlanReviewLifecycleSemanticsCorpus(t *testing.T) {
	tests := []planReviewCorpusCase{
		{
			name: "planned_to_in_progress_no_approved_designs_allows_advisory_design_coverage",
			tasks: []PlanTask{
				corpusTask("core", "Core platform task"),
				corpusTask("consumer-1", "Consumer one"),
				corpusTask("consumer-2", "Consumer two"),
				corpusTask("consumer-3", "Consumer three"),
			},
			dependencies: map[string][]string{
				"consumer-1": {"core"},
				"consumer-2": {"core"},
				"consumer-3": {"core"},
			},
			wantDisposition:  gate.DispositionApproved,
			wantScoreMin:     1,
			wantScoreMax:     1,
			wantFindingCount: 1,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "LOW",
				category:        "Design Coverage",
				messageContains: "has 3 dependents",
				count:           1,
			}},
		},
		{
			name: "planned_to_in_progress_needs_design_status_suppresses_corresponding_design_coverage",
			tasks: []PlanTask{
				corpusTaskWithStatus("core", "Core platform task", StatusNeedsDesign),
				corpusTask("consumer-1", "Consumer one"),
				corpusTask("consumer-2", "Consumer two"),
				corpusTask("consumer-3", "Consumer three"),
			},
			dependencies: map[string][]string{
				"consumer-1": {"core"},
				"consumer-2": {"core"},
				"consumer-3": {"core"},
			},
			wantDisposition:  gate.DispositionApproved,
			wantScoreMin:     0,
			wantScoreMax:     0,
			wantFindingCount: 0,
			forbidFindings: []planReviewFindingExpectation{{
				severity:        "LOW",
				category:        "Design Coverage",
				messageContains: "has 3 dependents",
			}},
		},
		{
			name: "planned_to_in_progress_missing_acceptance_criteria_blocks",
			tasks: []PlanTask{
				func() PlanTask {
					task := corpusTask("missing-ac", "Planned feature")
					task.AcceptanceCriteria = ""
					return task
				}(),
			},
			wantDisposition:  gate.DispositionNeedsRevision,
			wantScoreMin:     gate.SeverityCapBlockingScore,
			wantScoreMax:     gate.SeverityCapBlockingScore,
			wantFindingCount: 1,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "HIGH",
				category:        "Task Definition",
				messageContains: "has no acceptance criteria",
				count:           1,
			}},
		},
		{
			name:             "planned_to_in_progress_22_tasks_missing_estimates_allows_info_only",
			tasks:            corpusTasksMissingEstimates(22),
			wantDisposition:  gate.DispositionApproved,
			wantScoreMin:     0,
			wantScoreMax:     0,
			wantFindingCount: 1,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "INFO",
				category:        "Work Breakdown",
				messageContains: "22 of 22",
				count:           1,
			}},
		},
		{
			name:              "severity_cap_single_medium_allows_under_cap",
			tasks:             []PlanTask{corpusTask("clean", "Clean task")},
			syntheticFindings: corpusFindings("MEDIUM", 1),
			wantDisposition:   gate.DispositionApproved,
			wantScoreMin:      3,
			wantScoreMax:      3,
			wantFindingCount:  1,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "MEDIUM",
				category:        "Plan Review",
				messageContains: "synthetic medium finding 1",
				count:           1,
			}},
		},
		{
			name:              "severity_cap_two_medium_allows_at_small_release_budget",
			tasks:             []PlanTask{corpusTask("clean", "Clean task")},
			syntheticFindings: corpusFindings("MEDIUM", 2),
			wantDisposition:   gate.DispositionApproved,
			wantScoreMin:      6,
			wantScoreMax:      6,
			wantFindingCount:  2,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "MEDIUM",
				category:        "Plan Review",
				messageContains: "synthetic medium finding",
				count:           2,
			}},
		},
		{
			name:              "severity_cap_three_medium_blocks_above_small_release_budget",
			tasks:             []PlanTask{corpusTask("clean", "Clean task")},
			syntheticFindings: corpusFindings("MEDIUM", 3),
			wantDisposition:   gate.DispositionNeedsRevision,
			wantScoreMin:      9,
			wantScoreMax:      9,
			wantFindingCount:  3,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "MEDIUM",
				category:        "Plan Review",
				messageContains: "synthetic medium finding",
				count:           3,
			}},
		},
		{
			name:              "severity_cap_eight_medium_allows_at_large_release_budget",
			tasks:             corpusTasks(100),
			syntheticFindings: corpusFindings("MEDIUM", 8),
			wantDisposition:   gate.DispositionApproved,
			wantScoreMin:      24,
			wantScoreMax:      24,
			wantFindingCount:  8,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "MEDIUM",
				category:        "Plan Review",
				messageContains: "synthetic medium finding",
				count:           8,
			}},
		},
		{
			name:              "severity_cap_nine_medium_blocks_above_large_release_budget",
			tasks:             corpusTasks(100),
			syntheticFindings: corpusFindings("MEDIUM", 9),
			wantDisposition:   gate.DispositionNeedsRevision,
			wantScoreMin:      27,
			wantScoreMax:      27,
			wantFindingCount:  9,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "MEDIUM",
				category:        "Plan Review",
				messageContains: "synthetic medium finding",
				count:           9,
			}},
		},
		{
			name:              "severity_cap_single_critical_blocks_regardless_of_count",
			tasks:             []PlanTask{corpusTask("clean", "Clean task")},
			syntheticFindings: corpusFindings("CRITICAL", 1),
			wantDisposition:   gate.DispositionNeedsRevision,
			wantScoreMin:      gate.SeverityCapBlockingScore,
			wantScoreMax:      gate.SeverityCapBlockingScore,
			wantFindingCount:  1,
			wantFindings: []planReviewFindingExpectation{{
				severity:        "CRITICAL",
				category:        "Plan Review",
				messageContains: "synthetic critical finding 1",
				count:           1,
			}},
		},
		{
			name:  "severity_cap_high_plus_five_low_blocks_high_always_blocks",
			tasks: []PlanTask{corpusTask("clean", "Clean task")},
			syntheticFindings: append(
				corpusFindings("HIGH", 1),
				corpusFindings("LOW", 5)...,
			),
			wantDisposition:  gate.DispositionNeedsRevision,
			wantScoreMin:     gate.SeverityCapBlockingScore,
			wantScoreMax:     gate.SeverityCapBlockingScore,
			wantFindingCount: 6,
			wantFindings: []planReviewFindingExpectation{
				{
					severity:        "HIGH",
					category:        "Plan Review",
					messageContains: "synthetic high finding 1",
					count:           1,
				},
				{
					severity:        "LOW",
					category:        "Plan Review",
					messageContains: "synthetic low finding",
					count:           5,
				},
			},
		},
		{
			name: "removed_heuristic_high_priority_without_design_does_not_fire",
			tasks: []PlanTask{
				func() PlanTask {
					task := corpusTask("high-priority", "High priority payment work")
					task.Priority = PriorityHigh
					return task
				}(),
			},
			wantDisposition:  gate.DispositionApproved,
			wantScoreMin:     0,
			wantScoreMax:     0,
			wantFindingCount: 0,
			forbidFindings: []planReviewFindingExpectation{{
				category: "Design Coverage",
			}},
		},
		{
			name: "removed_heuristic_complexity_keywords_do_not_fire",
			tasks: []PlanTask{
				corpusTask("refactor", "Refactor routing flow"),
				corpusTask("migrate", "Migrate billing records"),
				corpusTask("architecture", "Architecture decision update"),
			},
			wantDisposition:  gate.DispositionApproved,
			wantScoreMin:     0,
			wantScoreMax:     0,
			wantFindingCount: 0,
			forbidFindings: []planReviewFindingExpectation{{
				category: "Design Coverage",
			}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := runPlanReviewCorpusCase(t, tc)

			if result.Disposition != tc.wantDisposition {
				t.Fatalf("Disposition = %q, want %q; findings: %+v", result.Disposition, tc.wantDisposition, result.Findings)
			}
			if result.Score < tc.wantScoreMin || result.Score > tc.wantScoreMax {
				t.Fatalf("Score = %f, want range [%f, %f]; findings: %+v", result.Score, tc.wantScoreMin, tc.wantScoreMax, result.Findings)
			}
			if len(result.Findings) != tc.wantFindingCount {
				t.Fatalf("finding count = %d, want %d; findings: %+v", len(result.Findings), tc.wantFindingCount, result.Findings)
			}
			for _, want := range tc.wantFindings {
				if got := countMatchingFindings(result.Findings, want); got != want.count {
					t.Errorf("matching findings for %+v = %d, want %d; all findings: %+v", want, got, want.count, result.Findings)
				}
			}
			for _, forbidden := range tc.forbidFindings {
				if got := countMatchingFindings(result.Findings, forbidden); got != 0 {
					t.Errorf("forbidden findings for %+v = %d, want 0; all findings: %+v", forbidden, got, result.Findings)
				}
			}
		})
	}
}

func TestPlanHygieneReview(t *testing.T) {
	declarations := map[plangate.RuleID]struct {
		emitted        bool
		estimatedHours float64
	}{
		plangate.RuleEffortEstimateMissing:     {emitted: true, estimatedHours: 0},
		plangate.RuleHighPriorityWithoutDesign: {emitted: false, estimatedHours: 1},
	}
	for _, rule := range plangate.Rules() {
		if !strings.HasPrefix(string(rule.ID), "plan.hygiene.") {
			continue
		}
		witness, declared := declarations[rule.ID]
		if !declared {
			t.Errorf("missing local emission declaration for %s", rule.ID)
			continue
		}
		delete(declarations, rule.ID)
		t.Run(string(rule.ID), func(t *testing.T) {
			task := corpusTask("1", "Planned work")
			task.Priority = PriorityHigh
			task.EstimatedHours = witness.estimatedHours
			task.WSJFFactors = &model.WSJFFactors{UserValue: 3, TimeCriticality: 3, RiskReduction: 3, JobSize: 3}
			input := PlanInput{
				Release:             model.Release{ID: "r", Status: "planned"},
				Tasks:               []PlanTask{task},
				releaseSeamEvidence: plangate.Graph{ReleaseID: "r"},
			}
			result, err := gate.NewPipeline("plan_review", PlanDimensions, AdvisoryBudgetForInput(input), ReleaseReviewGates()...).Run(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			if result.Disposition != gate.DispositionApproved || result.Score != 0 {
				t.Errorf("disposition = %s and score = %g, want APPROVED at zero", result.Disposition, result.Score)
			}
			if !witness.emitted {
				if len(result.Findings) != 0 {
					t.Fatalf("findings = %+v, want none", result.Findings)
				}
				return
			}
			if len(result.Findings) != 1 {
				t.Fatalf("findings = %+v, want one effort advisory", result.Findings)
			}
			finding := result.Findings[0]
			if finding.RuleID != string(rule.ID) || finding.Severity != "INFO" ||
				finding.Severity != string(rule.Severity) || finding.Source != rule.Source ||
				finding.ActionClass != "" || gate.IsBlockingFinding(finding.Severity, finding.ActionClass) != rule.Blocking ||
				finding.Category != "Work Breakdown" || finding.Message != "1 of 1 plannable tasks have no effort estimate" ||
				finding.RecommendationText() != "Add estimated_hours to tasks for better planning and tracking" {
				t.Errorf("effort finding = %+v, want the existing advisory with shared policy %+v", finding, rule)
			}
		})
	}
	for id := range declarations {
		t.Errorf("local emission declaration for unregistered hygiene rule %s", id)
	}
}

func runPlanReviewCorpusCase(t *testing.T, tc planReviewCorpusCase) *gate.ReviewResult {
	t.Helper()

	input := PlanInput{
		Release: model.Release{
			ID:     "rel-plan-review-corpus",
			Name:   "v6.3 plan review corpus",
			Status: "planned",
		},
		Tasks: applyCorpusDependencies(tc.tasks, tc.dependencies),
	}

	gates := []gate.Gate[PlanInput]{
		NewCompletenessGate(),
		NewDesignCoverageGate(),
	}
	if len(tc.syntheticFindings) > 0 {
		gates = append(gates, syntheticPlanReviewGate{findings: tc.syntheticFindings})
	}

	result, err := gate.NewPipeline("plan_review", PlanDimensions, AdvisoryBudgetForInput(input), gates...).Run(context.Background(), input)
	if err != nil {
		t.Fatalf("plan-review pipeline returned error: %v", err)
	}
	return result
}

func corpusTask(id, title string) PlanTask {
	return corpusTaskWithStatus(id, title, "todo")
}

func corpusTaskWithStatus(id, title, status string) PlanTask {
	return PlanTask{
		ID:                 id,
		Title:              title,
		AcceptanceCriteria: fmt.Sprintf("%s has measurable completion criteria", title),
		EstimatedHours:     1,
		Status:             status,
		Description:        fmt.Sprintf("%s has enough context for design triage", title),
		Priority:           PriorityMedium,
	}
}

func corpusTasksMissingEstimates(count int) []PlanTask {
	tasks := make([]PlanTask, 0, count)
	for i := 1; i <= count; i++ {
		task := corpusTask(fmt.Sprintf("task-%02d", i), fmt.Sprintf("Planned task %02d", i))
		task.EstimatedHours = 0
		tasks = append(tasks, task)
	}
	return tasks
}

func corpusTasks(count int) []PlanTask {
	tasks := make([]PlanTask, 0, count)
	for i := 1; i <= count; i++ {
		tasks = append(tasks, corpusTask(fmt.Sprintf("task-%02d", i), fmt.Sprintf("Planned task %02d", i)))
	}
	return tasks
}

func corpusFindings(severity string, count int) []gate.Finding {
	findings := make([]gate.Finding, 0, count)
	for i := 1; i <= count; i++ {
		findings = append(findings, gate.Finding{
			Severity:       severity,
			Category:       "Plan Review",
			Message:        fmt.Sprintf("synthetic %s finding %d", strings.ToLower(severity), i),
			Recommendation: new("Synthetic corpus fixture finding"),
		})
	}
	return findings
}

func applyCorpusDependencies(tasks []PlanTask, dependencies map[string][]string) []PlanTask {
	out := make([]PlanTask, len(tasks))
	copy(out, tasks)
	for i := range out {
		if deps, ok := dependencies[out[i].ID]; ok {
			out[i].DependsOn = append([]string(nil), deps...)
		}
	}
	return out
}

func countMatchingFindings(findings []gate.Finding, want planReviewFindingExpectation) int {
	count := 0
	for _, finding := range findings {
		if want.severity != "" && finding.Severity != want.severity {
			continue
		}
		if want.category != "" && finding.Category != want.category {
			continue
		}
		if want.messageContains != "" && !strings.Contains(finding.Message, want.messageContains) {
			continue
		}
		count++
	}
	return count
}
