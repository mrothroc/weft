package plangate

import (
	"fmt"
	"maps"
	"slices"
)

func evaluateReleaseScope(graph Graph, tasks []Task, roster map[string][]string, declarations map[string][]Reference) []Finding {
	if graph.ReleaseID == "" {
		return nil
	}
	findings := crossReleaseFindings(graph, tasks, roster, declarations)
	return append(findings, staleMembershipFindings(graph, tasks)...)
}

type externalPrerequisite struct {
	declared bool
	linked   bool
}

func externalPrerequisites(task Task, roster map[string][]string, references []Reference, edgesKnown bool) map[string]externalPrerequisite {
	targets := make(map[string]externalPrerequisite)
	for _, reference := range references {
		id := reference.TargetTaskID
		if _, inRoster := roster[id]; !inRoster && reference.Kind == Requires {
			targets[id] = externalPrerequisite{declared: true}
		}
	}
	if edgesKnown {
		for _, id := range task.DependsOn {
			if _, inRoster := roster[id]; !inRoster {
				target := targets[id]
				target.linked = true
				targets[id] = target
			}
		}
	}
	return targets
}

func crossReleaseFindings(graph Graph, tasks []Task, roster map[string][]string, declarations map[string][]Reference) []Finding {
	releasePrerequisites := make(map[string]bool, len(graph.ReleaseEdges))
	if graph.ReleaseEdgesKnown {
		for _, edge := range graph.ReleaseEdges {
			if edge.ReleaseID == graph.ReleaseID {
				releasePrerequisites[edge.DependsOnReleaseID] = true
			}
		}
	}

	var missingTaskEdges, missingReleaseEdges, missingTasks []Finding
	var unavailable bool
	for _, task := range tasks {
		targets := externalPrerequisites(task, roster, declarations[task.ID], graph.EdgesKnown)
		for _, id := range slices.Sorted(maps.Keys(targets)) {
			target := targets[id]
			membership := graph.TaskMemberships[id]
			unavailable = unavailable || !graph.ReleaseEdgesKnown
			switch {
			case membership.State == MembershipMissing:
				if target.declared {
					missingTasks = append(missingTasks, newFinding(RulePrerequisiteTaskMissing, []string{task.ID, id},
						fmt.Sprintf("Task %s declares prerequisite %s, which does not exist in the plan snapshot.", task.ID, id),
						"Correct or remove the prerequisite annotation."))
				}
			case membership.State != MembershipPresent || membership.ReleaseID == graph.ReleaseID:
				unavailable = true
			case !graph.EdgesKnown || !graph.ReleaseEdgesKnown:
				// Incomplete graphs cannot establish the absence of a link.
			case !target.linked:
				missingTaskEdges = append(missingTaskEdges, newFinding(RuleExternalPrerequisiteUntracked, []string{task.ID, id},
					fmt.Sprintf("Task %s declares external prerequisite %s without a direct task dependency.", task.ID, id),
					"Add the task dependency from the declaring task to its prerequisite."))
			case membership.ReleaseID != "" && !releasePrerequisites[membership.ReleaseID]:
				missingReleaseEdges = append(missingReleaseEdges, newFinding(RuleCrossReleaseDependencyMissing, []string{task.ID, id},
					fmt.Sprintf("Task %s depends on task %s, but release %s has no direct blocking dependency on release %s.", task.ID, id, graph.ReleaseID, membership.ReleaseID),
					fmt.Sprintf("Add the direct release dependency from %s to %s.", graph.ReleaseID, membership.ReleaseID)))
			}
		}
	}
	if !graph.EdgesKnown {
		return missingTasks
	}
	if unavailable {
		return append(missingTasks, newFinding(RuleCrossReleaseUnavailable, nil, "cross-release dependency evidence unavailable",
			"Retry plan review after external task membership and release dependencies can be read."))
	}
	return append(append(missingTaskEdges, missingReleaseEdges...), missingTasks...)
}
