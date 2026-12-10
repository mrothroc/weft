package plangate

import (
	"slices"
	"strconv"
)

const requiresNine = "[[requires: 9]]"

func releaseScopeCases() []Case {
	linked := []ReleaseEdge{{ReleaseID: "r", DependsOnReleaseID: "s"}}
	missingTaskEdge := wantsExternalPrerequisite("1", "9")
	missingReleaseEdge := wantsCrossReleaseDependency("1", "9", "r", "s")
	missingID := wantsMissingTask("1", "9")
	unavailable := wantsCrossUnavailable()
	backlog := wantsStaleMembership("1", "Backlog", "r")

	cases := []Case{
		{ID: "external_requires_missing", Graph: releaseFixture(requiresNine, "s"), Want: []Finding{missingTaskEdge}},
		{ID: "external_requires_unassigned", Graph: releaseFixture(requiresNine, ""), Want: []Finding{missingTaskEdge}},
		{ID: "external_requires_full_link", Graph: withReleaseEdges(releaseFixture(requiresNine, "s", "9"), linked)},
		{ID: "external_requires_unassigned_linked", Graph: releaseFixture(requiresNine, "", "9")},
		{ID: "external_requires_release_only", Graph: withReleaseEdges(releaseFixture(requiresNine, "s"), linked), Want: []Finding{missingTaskEdge}},
		{ID: "cross_task_edge_missing_release", Graph: releaseFixture("", "s", "9"), Want: []Finding{missingReleaseEdge}},
		{ID: "cross_task_edge_missing_release_with_requires", Graph: releaseFixture(requiresNine, "s", "9"), Want: []Finding{missingReleaseEdge}},
		{ID: "cross_task_edge_direct_release", Graph: withReleaseEdges(releaseFixture("", "s", "9"), linked)},
		{ID: "cross_task_edge_no_release", Graph: releaseFixture("", "", "9")},
		{ID: "cross_task_edge_reverse_release", Graph: withReleaseEdges(releaseFixture("", "s", "9"),
			[]ReleaseEdge{{ReleaseID: "s", DependsOnReleaseID: "r"}}), Want: []Finding{missingReleaseEdge}},
		{ID: "cross_task_edge_transitive_release", Graph: withReleaseEdges(releaseFixture("", "s", "9"),
			[]ReleaseEdge{{ReleaseID: "r", DependsOnReleaseID: "q"}, {ReleaseID: "q", DependsOnReleaseID: "s"}}), Want: []Finding{missingReleaseEdge}},
	}

	transitive := withReleaseEdges(releaseFixture(requiresNine, "s"), linked)
	transitive.Tasks[1].DependsOn = []string{"9"}
	repeated := releaseFixture(requiresNine, "s")
	repeated.Tasks[0].AcceptanceCriteria = requiresNine
	inRoster := releaseFixture(requiresTwo, "s")
	inRoster.Tasks[0].DependsOn = nil
	inRoster.Tasks[1].DependsOn = []string{"1"}
	deleted := releaseFixture("", "")
	deleted.Tasks[0].AcceptanceCriteria = requiresNine
	deleted.TaskMemberships["9"] = TaskMembership{State: MembershipMissing}
	unknownMembership := releaseFixture(requiresNine, "s", "8")
	unknownMembership.TaskMemberships["9"] = TaskMembership{State: MembershipUnknown}
	unknownMembership.TaskMemberships["8"] = TaskMembership{State: MembershipPresent, ReleaseID: "s"}
	unreadEndpoint := releaseFixture("", "s", "9", "8")
	delete(unreadEndpoint.TaskMemberships, "9")
	unreadEndpoint.TaskMemberships["8"] = TaskMembership{State: MembershipPresent, ReleaseID: "s"}
	conflict := releaseFixture(requiresNine, "r")
	unknownBoth := releaseFixture(requiresNine, "s")
	unknownBoth.TaskMemberships["9"] = TaskMembership{State: MembershipUnknown}
	unknownBoth.ReleaseEdgesKnown = false
	missingAndUnknown := releaseFixture(requiresNine, "")
	missingAndUnknown.TaskMemberships["9"] = TaskMembership{State: MembershipMissing}
	missingAndUnknown.ReleaseEdgesKnown = false
	unknownEdges := releaseFixture(requiresNine+"\nBacklog", "s", "9")
	unknownEdges.EdgesKnown = false
	unknownEdgesAndMissing := releaseFixture(requiresNine+"\nBacklog", "", "9")
	unknownEdgesAndMissing.EdgesKnown = false
	unknownEdgesAndMissing.TaskMemberships["9"] = TaskMembership{State: MembershipMissing}
	approved := releaseFixture("Backlog", "s", "9")
	blocked := releaseFixture("Backlog", "s", "9")
	blocked.Tasks[1].AcceptanceCriteria = ""
	unscoped := releaseFixture("Backlog", "s", "9")
	unscoped.ReleaseID = ""
	cases = append(cases,
		Case{ID: "external_requires_transitive_task_only", Graph: transitive, Want: []Finding{missingTaskEdge}},
		Case{ID: "external_requires_duplicate", Graph: repeated, Want: []Finding{missingTaskEdge}},
		Case{ID: "external_requires_in_roster", Graph: inRoster, Want: []Finding{wantPrerequisite("1", "2")}},
		Case{ID: "external_requires_missing_task", Graph: deleted, Want: []Finding{missingID}},
		Case{ID: "external_membership_unknown", Graph: unknownMembership, Want: []Finding{unavailable}},
		Case{ID: "external_membership_unknown_edge_target", Graph: unreadEndpoint, Want: []Finding{unavailable}},
		Case{ID: "external_membership_conflicts_with_roster", Graph: conflict, Want: []Finding{unavailable}},
		Case{ID: "cross_two_facets_unknown", Graph: unknownBoth, Want: []Finding{unavailable}},
		Case{ID: "cross_unknown_and_confirmed_missing", Graph: missingAndUnknown, Want: []Finding{missingID, unavailable}},
		Case{ID: "cross_task_edges_unknown", Graph: unknownEdges, Want: []Finding{wantUnavailable(), backlog}},
		Case{ID: "cross_task_edges_unknown_and_confirmed_missing", Graph: unknownEdgesAndMissing, Want: []Finding{wantUnavailable(), missingID, backlog}},
		Case{ID: "cross_and_stale_approved", Graph: approved, Want: []Finding{missingReleaseEdge, backlog}},
		Case{ID: "cross_and_stale_legacy_blocker", Graph: blocked, Want: []Finding{missingReleaseEdge, backlog}},
		Case{ID: "release_scope_opt_in", Graph: unscoped},
	)
	for _, tc := range []struct {
		id          string
		description string
	}{
		{"external_follows_from", "[[follows-from: 9]]"},
		{"external_prose_or_literal_prose", "Task 9 must go first."},
		{"external_prose_or_literal_code", "`[[requires: 9]]`"},
	} {
		g := releaseFixture(tc.description, "s")
		g.TaskMemberships = nil
		g.ReleaseEdgesKnown = false
		cases = append(cases, Case{ID: tc.id, Graph: g})
	}
	for _, tc := range []struct {
		id    string
		edges []ReleaseEdge
	}{
		{"nil", nil},
		{"empty", []ReleaseEdge{}},
		{"partial", linked},
	} {
		g := withReleaseEdges(releaseFixture("[[requires: 8]]", "s", "9"), tc.edges)
		g.ReleaseEdgesKnown = false
		g.TaskMemberships["8"] = TaskMembership{State: MembershipPresent}
		cases = append(cases, Case{ID: "cross_release_edges_unknown_" + tc.id, Graph: g, Want: []Finding{unavailable}})
	}
	cases = append(cases, staleMembershipCases()...)
	for _, c := range cases {
		for i := range c.Want {
			c.Want[i].SubjectTaskIDs = slices.Clone(c.Want[i].SubjectTaskIDs)
		}
	}
	return cases
}

func releaseFixture(description, targetRelease string, outbound ...string) Graph {
	g := fixture(task("1", description, append([]string{"2"}, outbound...)...), task("2", ""))
	g.ReleaseID = "r"
	g.ReleaseEdgesKnown = true
	g.TaskMemberships = map[string]TaskMembership{"9": {State: MembershipPresent, ReleaseID: targetRelease}}
	return g
}

func withReleaseEdges(g Graph, edges []ReleaseEdge) Graph {
	g.ReleaseEdges = slices.Clone(edges)
	return g
}

func staleMembershipCases() []Case {
	var cases []Case
	for _, tc := range []struct {
		id          string
		description string
		label       string
	}{
		{"backlog", "Backlog", "Backlog"},
		{"backlog_label", "Release: Backlog", "Release: Backlog"},
		{"no_release", "not in any release", "not in any release"},
		{"no_release_period", "not in any release.", "not in any release."},
		{"whitespace", "Work\r\n \tBacklog \t\r\n", "Backlog"},
		{"first_match", "not in any release.\nBacklog", "not in any release."},
		{"other_release_id", "Release: s", "Release: s"},
	} {
		g := releaseFixture(tc.description, "")
		g.KnownReleaseIDs, g.ReleaseIDsKnown = []string{"s"}, true
		cases = append(cases, Case{ID: "stale_membership_" + tc.id, Graph: g, Want: []Finding{wantsStaleMembership("1", tc.label, "r")}})
	}

	for _, tc := range []struct {
		id          string
		description string
		known       bool
	}{
		{"current", "Release: r", true},
		{"unknown", "Release: q", true},
		{"unread", "Release: s", false},
		{"near_miss_backlog", "Backlog cleanup", true},
		{"near_miss_case", "backlog", true},
		{"near_miss_prose", "This is not in any release yet", true},
		{"near_miss_name", "Release: Other Release", true},
		{"near_miss_trailing", "Release: s (planned)", true},
		{"near_miss_quote", "> Backlog", true},
		{"near_miss_inline", "`Backlog`\nRelease: `s`", true},
		{"near_miss_fence", "```text\nBacklog\nRelease: s\n```\n~~~\nnot in any release\n~~~", true},
		{"near_miss_acceptance", "Ordinary work", true},
	} {
		g := releaseFixture(tc.description, "")
		g.Tasks[0].AcceptanceCriteria = "Backlog"
		g.KnownReleaseIDs, g.ReleaseIDsKnown = []string{"r", "s"}, tc.known
		cases = append(cases, Case{ID: "stale_membership_" + tc.id, Graph: g})
	}
	return cases
}

func wantsExternalPrerequisite(taskID, targetID string) Finding {
	return expectedFinding(RuleExternalPrerequisiteUntracked, []string{taskID, targetID},
		"Task "+taskID+" declares external prerequisite "+targetID+" without a direct task dependency.",
		"Add the task dependency from the declaring task to its prerequisite.")
}

func wantsCrossReleaseDependency(taskID, targetID, releaseID, targetRelease string) Finding {
	return expectedFinding(RuleCrossReleaseDependencyMissing, []string{taskID, targetID},
		"Task "+taskID+" depends on task "+targetID+", but release "+releaseID+" has no direct blocking dependency on release "+targetRelease+".",
		"Add the direct release dependency from "+releaseID+" to "+targetRelease+".")
}

func wantsMissingTask(taskID, targetID string) Finding {
	return expectedFinding(RulePrerequisiteTaskMissing, []string{taskID, targetID},
		"Task "+taskID+" declares prerequisite "+targetID+", which does not exist in the plan snapshot.",
		"Correct or remove the prerequisite annotation.")
}

func wantsCrossUnavailable() Finding {
	return expectedFinding(RuleCrossReleaseUnavailable, nil, "cross-release dependency evidence unavailable",
		"Retry plan review after external task membership and release dependencies can be read.")
}

func wantsStaleMembership(taskID, label, releaseID string) Finding {
	return expectedFinding(RuleStaleMembershipText, []string{taskID},
		"Task "+taskID+" is assigned to release "+releaseID+" but its description contains "+strconv.Quote(label)+".",
		"Reconcile the description with the task's stored release membership.")
}
