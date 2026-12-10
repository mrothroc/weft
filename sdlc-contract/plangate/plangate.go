// Package plangate defines shared, deterministic release-plan seam checks.
package plangate

import (
	"fmt"
	"slices"
	"strings"
)

// Graph describes a complete release roster and any known task dependency edges.
type Graph struct {
	Tasks      []Task
	EdgesKnown bool

	// ReleaseID enables the release-scoped checks when set.
	ReleaseID string
	// TaskMemberships holds external evidence keyed by exact task ID.
	TaskMemberships map[string]TaskMembership
	// ReleaseEdges lists direct blocking release dependencies.
	ReleaseEdges []ReleaseEdge
	// ReleaseEdgesKnown asserts completeness for ReleaseID's outbound edges.
	ReleaseEdgesKnown bool
	// KnownReleaseIDs lists confirmed same-project description label IDs.
	KnownReleaseIDs []string
	// ReleaseIDsKnown asserts the caller resolved all description label IDs.
	ReleaseIDsKnown bool
}

// Task holds evidence for the seam checks. DependsOn lists outbound prerequisite IDs.
type Task struct {
	ID                              string
	Description, AcceptanceCriteria string
	DependsOn                       []string
	Plannable                       bool
	Title                           string // Display text. Shared predicates ignore it.
}

// MembershipState records the outcome of an authoritative task lookup.
type MembershipState string

const (
	MembershipUnknown MembershipState = ""
	MembershipMissing MembershipState = "missing"
	MembershipPresent MembershipState = "present"
)

// TaskMembership gives the release of a present task. An empty ID means unassigned.
type TaskMembership struct {
	State     MembershipState
	ReleaseID string
}

// ReleaseEdge points from the dependent release to its prerequisite release.
type ReleaseEdge struct {
	ReleaseID          string
	DependsOnReleaseID string
}

type RuleID string

const (
	RuleUntrackedPrerequisite         RuleID = "plan.seam.untracked_prerequisite"
	RuleZeroEdgeRelease               RuleID = "plan.seam.zero_edge_release"
	RuleCapstoneOrphan                RuleID = "plan.seam.capstone_orphan"
	RuleGraphUnavailable              RuleID = "plan.seam.graph_unavailable"
	RuleInvalidAnnotation             RuleID = "plan.annotation.invalid"
	RuleAmbiguousRole                 RuleID = "plan.annotation.ambiguous_role"
	RuleExternalPrerequisiteUntracked RuleID = "plan.seam.external_prerequisite_untracked"
	RuleCrossReleaseDependencyMissing RuleID = "plan.seam.cross_release_dependency_missing"
	RulePrerequisiteTaskMissing       RuleID = "plan.seam.prerequisite_task_missing"
	RuleCrossReleaseUnavailable       RuleID = "plan.seam.cross_release_unavailable"
	RuleStaleMembershipText           RuleID = "plan.membership.stale_text"
	RuleIntegrationUnwired            RuleID = "plan.seam.integration_unwired"
	RuleEffortEstimateMissing         RuleID = "plan.hygiene.effort_estimate_missing"
	RuleHighPriorityWithoutDesign     RuleID = "plan.hygiene.high_priority_without_design"
)

type Severity string

const severityInfo Severity = "INFO"

const sourceDeterministic = "deterministic"

// Rule declares the scoring and provenance policy for a finding.
type Rule struct {
	ID       RuleID
	Severity Severity
	Blocking bool
	Source   string
}

// Rules returns an independent copy of the registered policies.
func Rules() []Rule {
	return slices.Clone(rulePolicies[:])
}

// LookupRule returns the registered policy for id.
func LookupRule(id RuleID) (Rule, bool) {
	for _, rule := range rulePolicies {
		if rule.ID == id {
			return rule, true
		}
	}
	return Rule{}, false
}

var rulePolicies = [...]Rule{
	{ID: RuleUntrackedPrerequisite, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleZeroEdgeRelease, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleCapstoneOrphan, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleGraphUnavailable, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleInvalidAnnotation, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleAmbiguousRole, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleExternalPrerequisiteUntracked, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleCrossReleaseDependencyMissing, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RulePrerequisiteTaskMissing, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleCrossReleaseUnavailable, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleStaleMembershipText, Severity: severityInfo, Source: sourceDeterministic},
	{ID: RuleIntegrationUnwired, Severity: severityInfo, Source: sourceDeterministic},
	// Hygiene rules remain advisory unless a new operator decision changes the policy.
	{ID: RuleEffortEstimateMissing, Severity: severityInfo, Blocking: false, Source: sourceDeterministic},
	{ID: RuleHighPriorityWithoutDesign, Severity: severityInfo, Blocking: false, Source: sourceDeterministic},
}

// Finding reports one observation and the task IDs it concerns.
type Finding struct {
	RuleID         RuleID
	Severity       Severity
	Blocking       bool
	Source         string
	SubjectTaskIDs []string
	Message        string
	Recommendation string
}

// Evaluate returns deterministic seam findings for a release plan.
func Evaluate(graph Graph) []Finding {
	tasks := slices.Clone(graph.Tasks)
	slices.SortFunc(tasks, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })

	edges := make(map[string][]string, len(tasks))
	for _, task := range tasks {
		edges[task.ID] = task.DependsOn
	}

	var diagnostics, prerequisites []Finding
	var capstones, integrations []string
	var declarations map[string][]Reference
	if graph.ReleaseID != "" {
		declarations = make(map[string][]Reference, len(tasks))
	}
	for _, task := range tasks {
		annotations := ParseAnnotations(task.Description, task.AcceptanceCriteria)
		if declarations != nil {
			declarations[task.ID] = annotations.References
		}
		if len(annotations.Issues) > 0 {
			issue := annotations.Issues[0]
			diagnostics = append(diagnostics, newFinding(RuleInvalidAnnotation, []string{task.ID},
				fmt.Sprintf("Task %s has an invalid plan annotation in %s at line %d.", task.ID, issue.Field, issue.Line),
				"Use [[requires: ID]], [[follows-from: ID]], [[plan-role: capstone]], or [[plan-role: integration]]."))
		}
		if slices.Contains(annotations.Roles, Capstone) {
			capstones = append(capstones, task.ID)
		}
		if slices.Contains(annotations.Roles, Integration) {
			integrations = append(integrations, task.ID)
		}
		if graph.EdgesKnown {
			prerequisites = append(prerequisites, missingPrerequisites(task, annotations.References, edges)...)
		}
	}
	if len(capstones) > 1 {
		diagnostics = append(diagnostics, newFinding(RuleAmbiguousRole, capstones,
			"Multiple tasks declare the capstone role: "+strings.Join(capstones, ", ")+".",
			"Keep the capstone marker on only the intended capstone task."))
	}
	if !graph.EdgesKnown {
		diagnostics = append(diagnostics, newFinding(RuleGraphUnavailable, nil, "dependency graph unavailable",
			"Retry plan review after the dependency lookup is available."))
		return append(diagnostics, evaluateReleaseScope(graph, tasks, edges, declarations)...)
	}

	findings := append(diagnostics, prerequisites...)
	findings = append(findings, zeroEdgeRelease(tasks, edges)...)
	if len(capstones) == 1 {
		findings = append(findings, capstoneOrphans(capstones[0], tasks, edges)...)
	}
	findings = append(findings, evaluateReleaseScope(graph, tasks, edges, declarations)...)
	if graph.ReleaseID != "" {
		findings = append(findings, integrationUnwired(tasks, edges, integrations)...)
	}
	return findings
}

func capstoneOrphans(capstone string, tasks []Task, edges map[string][]string) []Finding {
	reached := releasePrerequisites(capstone, edges)
	subjects := []string{capstone}
	for _, task := range tasks {
		if !reached[task.ID] {
			subjects = append(subjects, task.ID)
		}
	}
	if len(subjects) == 1 {
		return nil
	}
	return []Finding{newFinding(RuleCapstoneOrphan, subjects,
		fmt.Sprintf("Capstone task %s cannot reach these tasks through release prerequisites: %s.", capstone, strings.Join(subjects[1:], ", ")),
		"Add the missing prerequisite edges for the intended capstone.")}
}

func releasePrerequisites(start string, edges map[string][]string) map[string]bool {
	reached := map[string]bool{start: true}
	remaining := []string{start}
	for len(remaining) > 0 {
		task := remaining[len(remaining)-1]
		remaining = remaining[:len(remaining)-1]
		for _, target := range edges[task] {
			if _, inRelease := edges[target]; inRelease && !reached[target] {
				reached[target] = true
				remaining = append(remaining, target)
			}
		}
	}
	return reached
}

func zeroEdgeRelease(tasks []Task, edges map[string][]string) []Finding {
	var plannable []string
	for _, task := range tasks {
		if task.Plannable {
			plannable = append(plannable, task.ID)
		}
	}
	if len(plannable) < 2 {
		return nil
	}
	for _, targets := range edges {
		for _, target := range targets {
			if _, intraRelease := edges[target]; intraRelease {
				return nil
			}
		}
	}
	return []Finding{newFinding(RuleZeroEdgeRelease, plannable,
		fmt.Sprintf("Release has %d plannable tasks and zero intra-release dependency edges. Tasks: %s.", len(plannable), strings.Join(plannable, ", ")),
		"Add dependency edges where tasks have prerequisites.")}
}

func missingPrerequisites(task Task, references []Reference, edges map[string][]string) []Finding {
	slices.SortFunc(references, func(a, b Reference) int { return strings.Compare(a.TargetTaskID, b.TargetTaskID) })
	var findings []Finding
	for _, reference := range references {
		target := reference.TargetTaskID
		_, inRelease := edges[target]
		if reference.Kind != Requires || !inRelease || slices.Contains(task.DependsOn, target) {
			continue
		}
		findings = append(findings, newFinding(RuleUntrackedPrerequisite, []string{task.ID, target},
			fmt.Sprintf("Task %s declares prerequisite %s without a direct dependency edge.", task.ID, target),
			"Add the dependency edge from the declaring task to its prerequisite."))
	}
	return findings
}

func newFinding(id RuleID, subjects []string, message, recommendation string) Finding {
	rule, ok := LookupRule(id)
	if !ok {
		panic("unregistered plan seam rule: " + string(id))
	}
	return Finding{
		RuleID: id, Severity: rule.Severity, Blocking: rule.Blocking, Source: rule.Source,
		SubjectTaskIDs: subjects, Message: message, Recommendation: recommendation,
	}
}
