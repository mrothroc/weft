// Package plan provides quality gates for evaluating release plan completeness.
package plan

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

// DefaultThreshold is the small-release advisory budget floor. Release-plan
// callers should prefer AdvisoryBudgetForInput so the budget scales with the
// number of plannable tasks. CRITICAL/HIGH findings always block.
const DefaultThreshold = float64(AdvisoryBudgetMin)

const (
	AdvisoryMediumWeight = 3
	AdvisoryLowWeight    = 1
	AdvisoryBudgetMin    = 6
	AdvisoryBudgetMax    = 24
)

// PlanDimensions defines the scoring dimensions for plan quality evaluation.
// Plan review uses severity-cap scoring rather than weighted scoring: INFO is
// advisory-only, MEDIUM/LOW count against the advisory budget, and
// CRITICAL/HIGH force NEEDS_REVISION.
var PlanDimensions = []gate.Dimension{
	{Name: "Plan Review", Weight: 1.0, Mode: gate.ScoreModeSeverityCap},
}

// CompletenessGate checks acceptance criteria, estimates and dependency cycles.
type CompletenessGate struct{}

// NewCompletenessGate creates a new CompletenessGate.
func NewCompletenessGate() *CompletenessGate {
	return &CompletenessGate{}
}

// Name returns the human-readable identifier for this gate.
func (g *CompletenessGate) Name() string {
	return "plan-completeness"
}

// Check evaluates the plan and returns findings for any completeness issues.
func (g *CompletenessGate) Check(_ context.Context, input PlanInput) ([]gate.Finding, error) {
	var findings []gate.Finding

	findings = append(findings, checkTaskDefinition(input.Tasks)...)
	effort, err := checkWorkBreakdown(input.Tasks)
	findings = append(findings, effort...)
	findings = append(findings, detectCycles(input.Tasks)...)

	return findings, err
}

// isPlannable reports whether a task is still "in the plan" — i.e. it has
// not yet started or finished. Plan-completeness checks (AC, effort estimates)
// only make sense for plannable tasks. Tasks already claimed/in_progress/
// completed/cancelled/blocked are past the planning stage; recommending plan
// hygiene on them is noise that blocks legitimate release transitions.
func isPlannable(t PlanTask) bool {
	switch t.Status {
	case StatusClaimed, StatusInProgress, StatusCompleted, StatusCancelled, StatusBlocked:
		return false
	}
	return true
}

// PlannableTaskCount returns the number of tasks that still participate in
// release-plan quality checks.
func PlannableTaskCount(tasks []PlanTask) int {
	count := 0
	for _, task := range tasks {
		if isPlannable(task) {
			count++
		}
	}
	return count
}

func AdvisoryBudgetForInput(input PlanInput) float64 {
	return float64(AdvisoryBudgetForTaskCount(PlannableTaskCount(input.Tasks)))
}

func AdvisoryBudgetForTaskCount(plannableTaskCount int) int {
	scaled := (plannableTaskCount*3 + 9) / 10
	if scaled < AdvisoryBudgetMin {
		return AdvisoryBudgetMin
	}
	if scaled > AdvisoryBudgetMax {
		return AdvisoryBudgetMax
	}
	return scaled
}

// checkTaskDefinition flags plannable tasks that are missing acceptance criteria.
func checkTaskDefinition(tasks []PlanTask) []gate.Finding {
	var findings []gate.Finding
	for _, t := range tasks {
		if !isPlannable(t) {
			continue
		}
		if strings.TrimSpace(t.AcceptanceCriteria) == "" {
			findings = append(findings, gate.Finding{
				Severity:       "HIGH",
				Category:       "Task Definition",
				TaskID:         t.ID,
				Message:        fmt.Sprintf("task %q has no acceptance criteria", t.Title),
				Recommendation: new("Add acceptance criteria defining measurable completion conditions"),
				Remedy:         taskUpdateRemedy(t.ID, "--acceptance-criteria", "<measurable completion criteria>"),
			})
		}
	}
	return findings
}

// checkWorkBreakdown flags when plannable tasks have no effort estimate.
// Produces a single finding with the count of unestimated tasks, not one per task.
func checkWorkBreakdown(tasks []PlanTask) ([]gate.Finding, error) {
	var count, plannable int
	for _, t := range tasks {
		if !isPlannable(t) {
			continue
		}
		plannable++
		if t.EstimatedHours == 0 {
			count++
		}
	}
	if count == 0 {
		return nil, nil
	}
	rule, ok := plangate.LookupRule(plangate.RuleEffortEstimateMissing)
	if !ok {
		return nil, fmt.Errorf("unregistered plan rule %q", plangate.RuleEffortEstimateMissing)
	}
	return []gate.Finding{{
		RuleID:         string(rule.ID),
		Severity:       string(rule.Severity),
		Source:         rule.Source,
		Category:       "Work Breakdown",
		Message:        fmt.Sprintf("%d of %d plannable tasks have no effort estimate", count, plannable),
		Recommendation: new("Add estimated_hours to tasks for better planning and tracking"),
		Remedy:         taskUpdateRemedy("<task-id>", "--estimated-hours", "<hours>"),
	}}, nil
}

// detectCycles uses Kahn's algorithm (topological sort) to find circular dependencies.
func detectCycles(tasks []PlanTask) []gate.Finding {
	// Build task ID set and adjacency structures.
	taskIDs := make(map[string]bool, len(tasks))
	titleByID := make(map[string]string, len(tasks))
	for _, t := range tasks {
		taskIDs[t.ID] = true
		titleByID[t.ID] = t.Title
	}

	// adjacency: maps each task to the tasks that depend on it (outgoing edges).
	// inDegree: counts how many dependencies each task has.
	adjacency := make(map[string][]string)
	inDegree := make(map[string]int)

	for _, t := range tasks {
		if _, ok := inDegree[t.ID]; !ok {
			inDegree[t.ID] = 0
		}
		for _, dep := range t.DependsOn {
			if !taskIDs[dep] {
				continue // skip references to tasks outside this plan
			}
			adjacency[dep] = append(adjacency[dep], t.ID)
			inDegree[t.ID]++
		}
	}

	// Kahn's algorithm: start with nodes that have in-degree 0.
	var queue []string
	for _, t := range tasks {
		if inDegree[t.ID] == 0 {
			queue = append(queue, t.ID)
		}
	}

	processed := 0
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		processed++
		for _, neighbor := range adjacency[node] {
			inDegree[neighbor]--
			if inDegree[neighbor] == 0 {
				queue = append(queue, neighbor)
			}
		}
	}

	// If not all tasks were processed, remaining tasks form cycles.
	if processed < len(tasks) {
		// Collect cycle members for the finding message.
		var cycleMembers []string
		for _, t := range tasks {
			if inDegree[t.ID] > 0 {
				cycleMembers = append(cycleMembers, fmt.Sprintf("%s (%s)", t.Title, t.ID))
			}
		}
		return []gate.Finding{{
			Severity:       "CRITICAL",
			Category:       "Dependencies",
			Message:        fmt.Sprintf("circular dependency detected among %d tasks: %s", len(cycleMembers), strings.Join(cycleMembers, ", ")),
			Recommendation: new("Remove or restructure dependencies to eliminate cycles"),
			Remedy:         remedy.Agent("weft tasks remove_dep --dependency-id <dependency-id>"),
		}}
	}

	return nil
}

// Compile-time assertion that CompletenessGate implements gate.Gate[PlanInput].
var _ gate.Gate[PlanInput] = (*CompletenessGate)(nil)
