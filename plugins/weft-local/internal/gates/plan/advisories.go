package plan

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// ReleaseSizeAdvisoryThreshold is the first roster size that warrants advice.
const ReleaseSizeAdvisoryThreshold = 20

const WSJFOrderUnavailable = "wsjf_order_unavailable"

// AdvisoriesGate reports local release planning observations at zero score cost.
type AdvisoriesGate struct{}

func NewAdvisoriesGate() *AdvisoriesGate { return &AdvisoriesGate{} }

func (*AdvisoriesGate) Name() string { return "plan-advisories" }

func (*AdvisoriesGate) Check(_ context.Context, input PlanInput) ([]review.Finding, error) {
	var findings []review.Finding
	if count := len(input.Tasks); count >= ReleaseSizeAdvisoryThreshold {
		findings = append(findings, review.Finding{
			Category: "release_size_oversize", Severity: "INFO",
			Message:        fmt.Sprintf("release has %d tasks. Aim for fewer than %d.", count, ReleaseSizeAdvisoryThreshold),
			Recommendation: new("Consider splitting planned scope across releases"),
		})
	}

	var unscored []string
	var scored []scoredPlanTask
	for _, task := range input.Tasks {
		if task.WSJFFactors == nil {
			unscored = append(unscored, task.ID)
			continue
		}
		scored = append(scored, scoredPlanTask{task: task, hundredths: model.WSJFHundredths(*task.WSJFFactors)})
	}
	if len(unscored) > 0 {
		findings = append(findings, review.Finding{
			Category: "wsjf_unscored", Severity: "INFO",
			Message:        fmt.Sprintf("%d release tasks are unscored for WSJF: %s", len(unscored), strings.Join(unscored, ", ")),
			Recommendation: new("Record user value, time criticality, risk reduction and job size"),
		})
	}
	if len(scored) < 2 {
		return findings, nil
	}
	if input.DependencyLookupFailed {
		return append(findings, review.Finding{
			Category: WSJFOrderUnavailable, Severity: "INFO",
			Message:        "WSJF order was not checked because task dependencies could not be read",
			Recommendation: new("Retry plan review when the dependency lookup is available"),
		}), nil
	}
	return append(findings, wsjfInversions(input.Tasks, scored)...), nil
}

type scoredPlanTask struct {
	task       PlanTask
	hundredths int
}

func wsjfInversions(tasks []PlanTask, scored []scoredPlanTask) []review.Finding {
	dependencies := make(map[string][]string, len(tasks))
	for _, task := range tasks {
		dependencies[task.ID] = task.DependsOn
	}

	var findings []review.Finding
	for index, later := range scored {
		var prerequisites map[string]bool
		for _, earlier := range scored[:index] {
			if earlier.hundredths >= later.hundredths {
				continue
			}
			if prerequisites == nil {
				prerequisites = releasePrerequisites(later.task.ID, dependencies)
			}
			if prerequisites[earlier.task.ID] {
				continue
			}
			high := model.FormatWSJF(&model.TaskWSJF{WSJFFactors: *later.task.WSJFFactors})
			low := model.FormatWSJF(&model.TaskWSJF{WSJFFactors: *earlier.task.WSJFFactors})
			findings = append(findings, review.Finding{
				Category: "wsjf_out_of_order", Severity: "INFO", TaskID: later.task.ID,
				Message:        fmt.Sprintf("task %s (WSJF %s) appears after task %s (WSJF %s) in the reviewed sequence", later.task.ID, high, earlier.task.ID, low),
				Recommendation: new("Use the WSJF-ranked release roster to prioritize work while respecting prerequisites"),
			})
			break
		}
	}
	return findings
}

// releasePrerequisites follows dependencies whose endpoints are in this roster.
func releasePrerequisites(id string, dependencies map[string][]string) map[string]bool {
	visited := map[string]bool{id: true}
	pending := []string{id}
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, prerequisite := range dependencies[current] {
			if _, inRelease := dependencies[prerequisite]; !inRelease || visited[prerequisite] {
				continue
			}
			visited[prerequisite] = true
			pending = append(pending, prerequisite)
		}
	}
	return visited
}
