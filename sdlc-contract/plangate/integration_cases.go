package plangate

import "strings"

const integrationMarker = "[[plan-role: integration]]"

func integrationCases() []Case {
	nearSink := integrationFixture(task("10", "", "2"), task("2", "", "1"), task("1", ""), task("3", ""))
	literal := integrationFixture(task("10", "`"+integrationMarker+"`", "2"), task("2", "", "1"), task("1", ""), task("3", ""))
	literal.Tasks[0].Title = integrationMarker
	literal.Tasks[0].AcceptanceCriteria += "\n~~~text\n" + integrationMarker + "\n~~~"

	bothDirections := integrationFixture(task("10", "", "1"), task("1", ""), task("2", "", "10"))
	bothDirections.Tasks[0].AcceptanceCriteria += "\n" + integrationMarker
	singleComponent := integrationFixture(task("10", integrationMarker), task("1", ""))
	blocked := integrationFixture(task("10", integrationMarker), task("1", ""))
	blocked.Tasks[1].AcceptanceCriteria = ""

	multiple := integrationFixture(task("3", "", "1"), task("20", integrationMarker), task("4", ""),
		task("10", integrationMarker, "1"), task("2", "", "20"), task("1", ""))
	multiple.Tasks[1].Plannable = false
	multiple.Tasks[2].Plannable = false
	multiple.Tasks[3].AcceptanceCriteria += "\n" + integrationMarker
	noComponents := integrationFixture(task("10", integrationMarker), task("1", ""))
	noComponents.Tasks[1].Plannable = false

	external := integrationFixture(task("10", integrationMarker, "9"), task("2", "", "1"), task("1", ""))
	external.TaskMemberships = map[string]TaskMembership{"9": {State: MembershipPresent}}
	external.ReleaseEdgesKnown = true
	unknown := integrationKeywordGraph(integrationMarker)
	unknown.EdgesKnown = false

	return []Case{
		{
			ID: "integration_keyword_false_pass", Graph: integrationKeywordGraph(integrationMarker),
			Want: []Finding{wantIntegrationUnwired("10", "1", "2", "20", "3")},
		},
		{ID: "integration_keyword_only", Graph: integrationKeywordGraph("")},
		{ID: "integration_near_sink_unmarked", Graph: nearSink},
		{ID: "integration_literal_and_title", Graph: literal},
		{ID: "integration_direct_both_directions", Graph: bothDirections},
		{
			ID: "integration_indirect_only", Graph: integrationFixture(task("10", integrationMarker, "2"), task("2", "", "1"), task("1", "")),
			Want: []Finding{wantIntegrationUnwired("10", "1")},
		},
		{
			ID: "integration_release_scope", Graph: integrationFixture(task("1", integrationMarker, "2"), task("2", ""), task("3", "")),
			Want: []Finding{wantIntegrationUnwired("1", "3")},
		},
		{ID: "integration_single_component", Graph: singleComponent, Want: []Finding{wantZeroEdges("1", "10"), wantIntegrationUnwired("10", "1")}},
		{ID: "integration_independent_blocker", Graph: blocked, Want: []Finding{wantZeroEdges("1", "10"), wantIntegrationUnwired("10", "1")}},
		{ID: "integration_multiple_markers", Graph: multiple, Want: []Finding{wantIntegrationUnwired("10", "2", "3"), wantIntegrationUnwired("20", "1", "3")}},
		{ID: "integration_empty_component_set", Graph: noComponents},
		{
			ID:    "integration_requires_is_not_an_edge",
			Graph: integrationFixture(task("10", integrationMarker+" [[requires: 1]]"), task("2", "", "1"), task("1", "")),
			Want:  []Finding{wantPrerequisite("10", "1"), wantIntegrationUnwired("10", "1", "2")},
		},
		{ID: "integration_external_endpoint", Graph: external, Want: []Finding{wantIntegrationUnwired("10", "1", "2")}},
		{ID: "integration_graph_unknown", Graph: unknown, Want: []Finding{wantUnavailable()}},
	}
}

func integrationFixture(tasks ...Task) Graph {
	g := fixture(tasks...)
	g.ReleaseID = "r"
	return g
}

func integrationKeywordGraph(description string) Graph {
	g := integrationFixture(task("10", description), task("20", ""), task("1", ""), task("2", "", "1"), task("3", ""))
	for i, title := range []string{"Exercise end-to-end flow", "Integrate everything", "Auth service", "Data module", "Queue worker"} {
		g.Tasks[i].Title = title
	}
	return g
}

func wantIntegrationUnwired(integration string, components ...string) Finding {
	return expectedFinding("plan.seam.integration_unwired", append([]string{integration}, components...),
		"Integration task "+integration+" is missing a direct dependency link for "+strings.Join(components, ", ")+".",
		"Add the direct dependencies in the direction the work requires, or review whether this task integrates the release.")
}
