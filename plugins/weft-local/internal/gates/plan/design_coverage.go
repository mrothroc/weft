package plan

import (
	"context"
	"fmt"
	"strings"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// DesignCoverageGate checks that tasks requiring design documents have them,
// and flags structural complexity indicators that suggest design is needed.
type DesignCoverageGate struct{}

// NewDesignCoverageGate creates a new DesignCoverageGate.
func NewDesignCoverageGate() *DesignCoverageGate {
	return &DesignCoverageGate{}
}

// Name returns the human-readable identifier for this gate.
func (g *DesignCoverageGate) Name() string {
	return "plan-design-coverage"
}

// Check evaluates the plan for design coverage issues.
// It delegates to individual check functions, aggregating their findings.
func (g *DesignCoverageGate) Check(_ context.Context, input PlanInput) ([]gate.Finding, error) {
	var findings []gate.Finding

	findings = append(findings, checkHighDependencyCount(input.Tasks)...)
	findings = append(findings, checkMissingDescription(input.Tasks)...)

	return findings, nil
}

// designCoverageSkipStatuses contains statuses for which design-coverage
// recommendations are silenced. Two reasons a task is skipped:
//
//  1. The task is already in a design-related status (needs_design, design_ready,
//     ready_for_implementation) — recommending design attention is redundant.
//  2. The task has moved past the design decision point (claimed, in_progress,
//     completed, cancelled, blocked) — recommending design now is noise: either
//     design happened, or the task is too far along to retroactively force it.
//
// Without this list, completed tasks get flagged for "no design document"
// every time the plan-review gate runs, which blocks `releases update --status
// in_progress` indefinitely on releases that have any completed work.
var designCoverageSkipStatuses = map[string]bool{
	StatusNeedsDesign:            true,
	StatusDesignReady:            true,
	StatusReadyForImplementation: true,
	StatusClaimed:                true,
	StatusInProgress:             true,
	StatusCompleted:              true,
	StatusCancelled:              true,
	StatusBlocked:                true,
}

// inDesignStatus reports whether design-coverage recommendations should be
// skipped for this task. See designCoverageSkipStatuses for rationale.
func inDesignStatus(t PlanTask) bool {
	return designCoverageSkipStatuses[t.Status]
}

// hasDesignCoverage reports whether the task's lifecycle status already
// represents design coverage in the plan gate's bounded context.
func hasDesignCoverage(t PlanTask) bool {
	return inDesignStatus(t)
}

// highDependencyThreshold is the minimum number of dependents that triggers
// a design coverage finding.
const highDependencyThreshold = 3

// checkHighDependencyCount flags tasks that are depended on by 3+ other tasks
// and are not already in a design status.
func checkHighDependencyCount(tasks []PlanTask) []gate.Finding {
	// Count how many tasks reference each task ID in their DependsOn.
	dependentCount := make(map[string]int, len(tasks))
	for _, t := range tasks {
		for _, dep := range t.DependsOn {
			dependentCount[dep]++
		}
	}

	var findings []gate.Finding
	for _, t := range tasks {
		if hasDesignCoverage(t) {
			continue
		}
		if dependentCount[t.ID] >= highDependencyThreshold {
			findings = append(findings, gate.Finding{
				Severity: "LOW",
				Category: "Design Coverage",
				TaskID:   t.ID,
				// Use a plain ASCII hyphen (not an em-dash) so the message
				// renders identically across terminals AND matches any
				// sibling plugin's copy of this gate. The cross-repo
				// behavioral corpus pins both sides to byte-equivalent
				// finding text.
				Message: fmt.Sprintf("task %q has %d dependents - consider requiring a design document",
					t.Title, dependentCount[t.ID]),
				Recommendation: new("High-fan-out tasks may benefit from upfront design; review whether this task needs design coverage before implementation"),
				Remedy:         taskUpdateRemedy(t.ID, "--status", "needs_design"),
			})
		}
	}
	return findings
}

// checkMissingDescription flags tasks with an empty description.
func checkMissingDescription(tasks []PlanTask) []gate.Finding {
	var findings []gate.Finding
	for _, t := range tasks {
		if strings.TrimSpace(t.Description) == "" {
			findings = append(findings, gate.Finding{
				Severity:       "INFO",
				Category:       "Design Coverage",
				TaskID:         t.ID,
				Message:        fmt.Sprintf("task %q has no description", t.Title),
				Recommendation: new("Add a description so design necessity can be evaluated"),
				Remedy:         taskUpdateRemedy(t.ID, "--description", "<description>"),
			})
		}
	}
	return findings
}

// Compile-time assertion that DesignCoverageGate implements gate.Gate[PlanInput].
var _ gate.Gate[PlanInput] = (*DesignCoverageGate)(nil)
