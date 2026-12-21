package plan

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

// SeamGate checks declared prerequisites and the release dependency graph.
type SeamGate struct{}

func (SeamGate) Name() string { return "plan-seams" }

func (SeamGate) Check(_ context.Context, input PlanInput) ([]review.Finding, error) {
	var findings []review.Finding
	for _, finding := range plangate.Evaluate(seamGraph(input)) {
		local := review.Finding{
			RuleID: string(finding.RuleID), Severity: string(finding.Severity),
			Category: "Dependencies", Source: finding.Source,
			Message: finding.Message, Recommendation: new(finding.Recommendation),
		}
		switch finding.RuleID {
		case plangate.RuleUntrackedPrerequisite, plangate.RuleCapstoneOrphan,
			plangate.RuleExternalPrerequisiteUntracked, plangate.RuleCrossReleaseDependencyMissing,
			plangate.RulePrerequisiteTaskMissing, plangate.RuleIntegrationUnwired:
			local.TaskID = finding.SubjectTaskIDs[0]
		case plangate.RuleInvalidAnnotation:
			local.TaskID = finding.SubjectTaskIDs[0]
			local.Category = "Plan Annotations"
		case plangate.RuleStaleMembershipText:
			local.TaskID = finding.SubjectTaskIDs[0]
			local.Category = "Release Membership"
		case plangate.RuleAmbiguousRole:
			local.Category = "Plan Annotations"
		}
		if local.TaskID != "" {
			local.Remedy = remedy.Agent(fmt.Sprintf("weft tasks get --task-id %s", local.TaskID))
		} else {
			local.Remedy = remedy.Agent(fmt.Sprintf("weft releases get --release-id %s", releaseIDOr(input.Release.ID)))
		}
		findings = append(findings, local)
	}
	return findings, nil
}

func seamGraph(input PlanInput) plangate.Graph {
	graph := input.releaseSeamEvidence
	graph.Tasks = make([]plangate.Task, 0, len(input.Tasks))
	graph.EdgesKnown = !input.DependencyLookupFailed
	for _, task := range input.Tasks {
		graph.Tasks = append(graph.Tasks, plangate.Task{
			ID: task.ID, Title: task.Title, Description: task.Description, AcceptanceCriteria: task.AcceptanceCriteria,
			DependsOn: task.DependsOn, Plannable: isPlannable(task),
		})
	}
	return graph
}

// ReleaseReviewGates returns the gate list for store-backed release plan reviews.
func ReleaseReviewGates() []review.Gate[PlanInput] {
	return []review.Gate[PlanInput]{
		NewCompletenessGate(), NewDesignCoverageGate(), NewAdvisoriesGate(), SeamGate{},
	}
}
