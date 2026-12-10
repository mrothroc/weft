package plangate

import (
	"strconv"
	"strings"
)

const (
	capstoneMarker = "[[plan-role: capstone]]"
	requiresTwo    = "[[requires: 2]]"
)

// Cases returns fresh release plans and their canonical seam findings.
func Cases() []Case {
	cases := []Case{
		{ID: "requires_missing_direct_edge", Graph: fixture(task("1", requiresTwo), task("2", ""), task("3", "", "2")), Want: []Finding{wantPrerequisite("1", "2")}},
		{ID: "requires_matched_direct_edge", Graph: fixture(Task{ID: "1", Plannable: true, AcceptanceCriteria: requiresTwo, DependsOn: []string{"2"}}, task("2", ""))},
		{ID: "requires_transitive_only", Graph: fixture(task("1", requiresTwo, "3"), task("2", ""), task("3", "", "2")), Want: []Finding{wantPrerequisite("1", "2")}},
		{ID: "requires_reverse_only", Graph: fixture(task("1", requiresTwo), task("2", "", "1")), Want: []Finding{wantPrerequisite("1", "2")}},
		{ID: "requires_external_target", Graph: fixture(task("1", "[[requires: 9]]", "2"), task("2", ""))},
		{ID: "follows_from_only", Graph: prerequisiteProse("[[follows-from: 2]]")},

		{ID: "prose_follow_on_to", Graph: prerequisiteProse("Follow-on to task 2")},
		{ID: "prose_split_from", Graph: prerequisiteProse("Split from task 2")},
		{ID: "prose_prerequisite_as_subject", Graph: prerequisiteProse("Task 2 must run before this")},
		{ID: "prose_after_pr", Graph: prerequisiteProse("After PR #2 merged, the symptoms appeared")},

		sixteenPrerequisites(),
		{ID: "zero_edge_two_plannable", Graph: fixture(task("1", ""), task("2", "")), Want: []Finding{wantZeroEdges("1", "2")}},
		{ID: "seam_alongside_legacy_blocker", Graph: fixture(task("1", requiresTwo), Task{ID: "2", Plannable: true, Description: "Work"}), Want: []Finding{wantPrerequisite("1", "2"), wantZeroEdges("1", "2")}},
		{ID: "zero_edge_one_plannable", Graph: fixture(task("1", ""), Task{ID: "2"})},
		{ID: "zero_edge_empty_or_single_empty", Graph: fixture()},
		{ID: "zero_edge_empty_or_single_single", Graph: fixture(task("1", ""))},
		{ID: "zero_edge_external_edge_only", Graph: fixture(task("1", "", "9"), task("2", "")), Want: []Finding{wantZeroEdges("1", "2")}},
		{ID: "zero_edge_local_edge", Graph: fixture(task("1", "", "2"), task("2", ""))},
		{ID: "zero_edge_attaches_historical_prerequisite", Graph: fixture(task("1", "", "3"), task("2", ""), Task{ID: "3"})},
		{ID: "zero_edge_historical_edge_only", Graph: fixture(task("1", ""), task("2", ""), Task{ID: "3", DependsOn: []string{"4"}}, Task{ID: "4"})},

		{ID: "marked_capstone_orphan", Graph: fixture(task("1", capstoneMarker, "2"), task("2", ""), task("3", "")), Want: []Finding{wantOrphans("1", "3")}},
		{ID: "marked_capstone_orphan_cancelled", Graph: fixture(task("1", capstoneMarker, "2"), task("2", ""), Task{ID: "3"}), Want: []Finding{wantOrphans("1", "3")}},
		{ID: "marked_capstone_transitive_complete", Graph: fixture(task("1", capstoneMarker, "3"), task("2", ""), task("3", "", "2"))},
		{ID: "marked_capstone_reverse_edge", Graph: fixture(task("1", capstoneMarker, "2"), task("2", ""), task("3", "", "1")), Want: []Finding{wantOrphans("1", "3")}},
		{ID: "marked_capstone_external_endpoint", Graph: fixture(task("1", capstoneMarker, "9"), task("2", "", "3"), task("3", "")), Want: []Finding{wantOrphans("1", "2", "3")}},
		{ID: "marked_capstone_cycle", Graph: fixture(task("1", capstoneMarker, "2"), task("2", "", "1"), task("3", "")), Want: []Finding{wantOrphans("1", "3")}},
		{ID: "two_capstone_markers", Graph: fixture(task("2", capstoneMarker), task("3", ""), task("1", capstoneMarker, "2")), Want: []Finding{wantAmbiguous("1", "2")}},
		{ID: "structural_sink_unmarked", Graph: fixture(task("1", "", "3"), task("2", ""), task("3", "", "2"))},
		{ID: "near_sink_unmarked", Graph: fixture(task("1", "", "2"), task("2", ""), task("3", "", "2"))},
		{ID: "integration_marker_only", Graph: fixture(task("1", "[[plan-role: integration]]", "2"), task("2", ""), task("3", ""))},

		{ID: "unknown_graph", Graph: Graph{Tasks: []Task{task("1", capstoneMarker+" "+requiresTwo), task("2", "")}}, Want: []Finding{wantUnavailable()}},
		{ID: "known_empty_graph", Graph: fixture(task("1", capstoneMarker+" "+requiresTwo), task("2", "")), Want: []Finding{wantPrerequisite("1", "2"), wantZeroEdges("1", "2"), wantOrphans("1", "2")}},
		{ID: "unknown_graph_partial_and_invalid", Graph: Graph{Tasks: []Task{task("1", capstoneMarker, "2"), task("2", capstoneMarker+" [[unknown: 1]]")}}, Want: []Finding{wantInvalid("2", "description", "1"), wantAmbiguous("1", "2"), wantUnavailable()}},

		exactIDCase(),
		{ID: "annotations_code_literals", Graph: prerequisiteProse("`[[requires: 2]]` and `[[unknown]]`\n```go\n[[requires: 2]]\n```\n~~~\n[[unknown]]\n~~~")},
		{ID: "annotations_literal_delimiters_end", Graph: prerequisiteProse("```\n[[unknown]]\n```\n`[[unknown]]` " + requiresTwo + "\nAn unmatched opener ` " + requiresTwo), Want: []Finding{wantPrerequisite("1", "2")}},
	}
	for _, malformed := range []struct{ id, text string }{
		{"kind", "[[unknown: 3]] " + requiresTwo},
		{"id", "[[requires: +3]] " + requiresTwo},
		{"role", "[[plan-role: build]] " + requiresTwo},
		{"nested", "[[unknown: " + requiresTwo},
		{"unmatched", "[[unknown: 3\n" + requiresTwo},
	} {
		cases = append(cases, Case{
			ID:    "annotations_invalid_with_valid_sibling_" + malformed.id,
			Graph: prerequisiteProse(malformed.text),
			Want:  []Finding{wantInvalid("1", "description", "1"), wantPrerequisite("1", "2")},
		})
	}
	cases = append(cases, releaseScopeCases()...)
	return append(cases, integrationCases()...)
}

func task(id, description string, dependencies ...string) Task {
	if description == "" {
		description = "Perform the work"
	}
	return Task{
		ID: id, Description: description, AcceptanceCriteria: "Verify the result",
		DependsOn: dependencies, Plannable: true,
	}
}

func fixture(tasks ...Task) Graph {
	return Graph{Tasks: tasks, EdgesKnown: true}
}

func prerequisiteProse(description string) Graph {
	return fixture(task("1", description), task("2", ""), task("3", "", "2"))
}

func exactIDCase() Case {
	const hexID = "0000000000000012"
	first := task("1", capstoneMarker+" [[requires: "+hexID+"]] [[follows-from: "+hexID+"]]", "12")
	first.AcceptanceCriteria = "[[requires: " + hexID + "]] " + capstoneMarker
	return Case{
		ID:    "annotations_exact_ids_and_dedup",
		Graph: fixture(first, task("12", ""), task(hexID, "")),
		Want:  []Finding{wantPrerequisite("1", hexID), wantOrphans("1", hexID)},
	}
}

func sixteenPrerequisites() Case {
	ids := make([]string, 0, 16)
	tasks := make([]Task, 1, 17)
	want := make([]Finding, 0, 18)
	var description strings.Builder
	description.WriteString(capstoneMarker)
	for i := 10; i < 26; i++ {
		id := strconv.Itoa(i)
		ids = append(ids, id)
		description.WriteString(" [[requires: " + id + "]]")
		tasks = append(tasks, task(id, ""))
		want = append(want, wantPrerequisite("1", id))
	}
	tasks[0] = task("1", description.String())
	want = append(want, wantZeroEdges(append([]string{"1"}, ids...)...), wantOrphans("1", ids...))
	return Case{ID: "capstone_sixteen_requires_no_edges", Graph: fixture(tasks...), Want: want}
}

func expectedFinding(id RuleID, subjects []string, message, recommendation string) Finding {
	return Finding{
		RuleID: id, Severity: "INFO", Source: "deterministic", SubjectTaskIDs: subjects,
		Message: message, Recommendation: recommendation,
	}
}

func wantPrerequisite(taskID, targetID string) Finding {
	return expectedFinding(RuleUntrackedPrerequisite, []string{taskID, targetID},
		"Task "+taskID+" declares prerequisite "+targetID+" without a direct dependency edge.",
		"Add the dependency edge from the declaring task to its prerequisite.")
}

func wantZeroEdges(ids ...string) Finding {
	return expectedFinding(RuleZeroEdgeRelease, ids,
		"Release has "+strconv.Itoa(len(ids))+" plannable tasks and zero intra-release dependency edges. Tasks: "+strings.Join(ids, ", ")+".",
		"Add dependency edges where tasks have prerequisites.")
}

func wantOrphans(capstone string, orphans ...string) Finding {
	return expectedFinding(RuleCapstoneOrphan, append([]string{capstone}, orphans...),
		"Capstone task "+capstone+" cannot reach these tasks through release prerequisites: "+strings.Join(orphans, ", ")+".",
		"Add the missing prerequisite edges for the intended capstone.")
}

func wantUnavailable() Finding {
	return expectedFinding(RuleGraphUnavailable, nil, "dependency graph unavailable",
		"Retry plan review after the dependency lookup is available.")
}

func wantInvalid(id, field, line string) Finding {
	return expectedFinding(RuleInvalidAnnotation, []string{id}, "Task "+id+" has an invalid plan annotation in "+field+" at line "+line+".",
		"Use [[requires: ID]], [[follows-from: ID]], [[plan-role: capstone]], or [[plan-role: integration]].")
}

func wantAmbiguous(ids ...string) Finding {
	return expectedFinding(RuleAmbiguousRole, ids, "Multiple tasks declare the capstone role: "+strings.Join(ids, ", ")+".",
		"Keep the capstone marker on only the intended capstone task.")
}
