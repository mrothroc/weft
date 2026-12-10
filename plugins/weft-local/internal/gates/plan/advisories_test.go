package plan_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/plan/plantestutil"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

func scoredTask(id string, value, size int, dependencies ...string) plan.PlanTask {
	return plan.PlanTask{
		ID: id, DependsOn: dependencies,
		WSJFFactors: &model.WSJFFactors{UserValue: value, TimeCriticality: value, RiskReduction: value, JobSize: size},
	}
}

func TestPlanningAdvisoryOrder(t *testing.T) {
	low, high := scoredTask("low", 4, 3), scoredTask("high", 10, 3)
	unscored := plan.PlanTask{ID: "unscored"}
	tests := []struct {
		name     string
		tasks    []plan.PlanTask
		witness  string
		unscored bool
	}{
		{name: "empty"},
		{name: "legacy", tasks: []plan.PlanTask{unscored}, unscored: true},
		{name: "descending", tasks: []plan.PlanTask{high, low}},
		{name: "equal", tasks: []plan.PlanTask{low, scoredTask("equal", 8, 6)}},
		{name: "gap", tasks: []plan.PlanTask{low, unscored, high}, witness: "low", unscored: true},
		{name: "prerequisite", tasks: []plan.PlanTask{low, scoredTask("high", 10, 3, "low")}},
		{name: "transitive through unscored", tasks: []plan.PlanTask{low, {ID: "unscored", DependsOn: []string{"low"}}, scoredTask("high", 10, 3, "unscored")}, unscored: true},
		{name: "reverse edge", tasks: []plan.PlanTask{scoredTask("low", 4, 3, "high"), high}, witness: "low"},
		{name: "outside prerequisite", tasks: []plan.PlanTask{scoredTask("low", 4, 3, "outside"), scoredTask("high", 10, 3, "outside")}, witness: "low"},
		{name: "path leaves roster", tasks: []plan.PlanTask{low, scoredTask("high", 10, 3, "outside")}, witness: "low"},
		{name: "exempt first witness", tasks: []plan.PlanTask{low, scoredTask("other", 4, 3), scoredTask("high", 10, 3, "low")}, witness: "other"},
		{name: "cycle and repeated edges", tasks: []plan.PlanTask{scoredTask("low", 4, 3, "high"), scoredTask("high", 10, 3, "low", "low")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := plan.PlanInput{Tasks: tc.tasks}
			var want []review.Finding
			if tc.unscored {
				want = append(want, review.Finding{Category: "wsjf_unscored", Severity: "INFO", Message: "1 release tasks are unscored for WSJF: unscored"})
			}
			if tc.witness != "" {
				want = append(want, review.Finding{
					Category: "wsjf_out_of_order", Severity: "INFO", TaskID: "high",
					Message: fmt.Sprintf("task high (WSJF 10.00) appears after task %s (WSJF 4.00) in the reviewed sequence", tc.witness),
				})
			}
			got, err := plan.NewAdvisoriesGate().Check(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			for i := range got {
				got[i].Recommendation = nil
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("findings = %+v, want %+v", got, want)
			}
			if tc.name == "cycle and repeated edges" {
				findings, err := plan.NewCompletenessGate().Check(t.Context(), input)
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range findings {
					if f.Severity == "CRITICAL" && strings.Contains(f.Message, "circular dependency") {
						return
					}
				}
				t.Fatal("existing cycle finding missing")
			}
		})
	}
}

func TestPlanningAdvisorySize(t *testing.T) {
	var roster []plan.PlanTask
	for i := range 22 {
		task := scoredTask(fmt.Sprint(i), 4, 3)
		task.Status = []string{plan.StatusCompleted, plan.StatusBlocked, plan.StatusInProgress}[i%3]
		roster = append(roster, task)
	}
	roster[19].Status = plan.StatusCancelled
	for _, count := range []int{19, 20, 22} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			got, err := plan.NewAdvisoriesGate().Check(t.Context(), plan.PlanInput{Tasks: roster[:count]})
			if err != nil {
				t.Fatal(err)
			}
			if count < 20 {
				if len(got) != 0 {
					t.Fatalf("unexpected finding: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Category != "release_size_oversize" || got[0].Severity != "INFO" || got[0].ActionClass != "" ||
				got[0].Message != fmt.Sprintf("release has %d tasks. Aim for fewer than 20.", count) {
				t.Fatalf("unexpected findings: %+v", got)
			}
		})
	}
}

func TestPlanningAdvisoriesHaveZeroCostAtBudget(t *testing.T) {
	tasks := make([]plan.PlanTask, 20)
	for i := range tasks {
		tasks[i] = scoredTask(fmt.Sprint(i), i/2+1, 3)
	}
	got, err := plan.NewAdvisoriesGate().Check(t.Context(), plan.PlanInput{Tasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	// The first two tasks tie at the lowest score. Each later task has exactly
	// one order witness, plus the single release-size finding.
	if len(got) != 19 {
		t.Fatalf("want 19 findings, got %+v", got)
	}
	budget := plan.AdvisoryBudgetForInput(plan.PlanInput{Tasks: tasks})
	existing := make([]review.Finding, int(budget))
	for i := range existing {
		existing[i].Severity = "LOW"
	}
	got = append(got, existing...)
	policy := review.ScoringPolicyFromDimensions(plan.PlanDimensions, budget)
	score := review.SeverityCapScore(got)
	if score != budget || review.DeriveDispositionWithPolicy(score, policy) != review.DispositionApproved {
		t.Fatalf("the advisories changed the result at the existing budget: score=%v budget=%v", score, budget)
	}
}

func TestPlanningAdvisories_LegacyCorpusDisposition(t *testing.T) {
	fixtures, err := plantestutil.LoadCorpus(corpusDirOrSkip(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			input := plan.PlanInput{Tasks: fixture.ToPlanTasks()}
			budget := plan.AdvisoryBudgetForInput(input)
			run := func(gates ...review.Gate[plan.PlanInput]) *review.ReviewResult {
				t.Helper()
				result, err := review.NewPipeline("corpus", plan.PlanDimensions, budget, gates...).Run(t.Context(), input)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			base := run(plan.NewCompletenessGate(), plan.NewDesignCoverageGate())
			withAdvice := run(plan.NewCompletenessGate(), plan.NewDesignCoverageGate(), plan.NewAdvisoriesGate())
			if fixture.Name == "06_no_wiring" && (base.Score != 0 || base.Disposition != review.DispositionApproved) {
				t.Errorf("unmarked plan should be approved with score 0: %+v", base)
			}
			if withAdvice.Score != base.Score || withAdvice.Disposition != base.Disposition {
				t.Fatalf("local advisories changed legacy disposition: base=%+v with=%+v", base, withAdvice)
			}
			var unscored, flagged, inversions int
			for _, task := range input.Tasks {
				if task.WSJFFactors == nil {
					unscored++
				}
			}
			for _, finding := range withAdvice.Findings {
				switch finding.Category {
				case "wsjf_unscored":
					flagged++
				case "wsjf_out_of_order":
					inversions++
				}
			}
			if (flagged == 1) != (unscored > 0) || flagged > 1 || (unscored == len(input.Tasks) && inversions != 0) {
				t.Fatalf("unexpected reporting for legacy tasks: %+v", withAdvice.Findings)
			}
		})
	}
}
