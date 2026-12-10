package plangate

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type conformanceT struct{ *testing.T }

func (t conformanceT) Run(name string, f func(ConformanceT)) bool {
	return t.T.Run(name, func(st *testing.T) { f(conformanceT{st}) })
}

func TestEvaluateConformance(t *testing.T) {
	RunConformance(conformanceT{t}, Evaluate)
}

func TestContractSchema(t *testing.T) {
	wantIDs := []RuleID{
		"plan.seam.untracked_prerequisite", "plan.seam.zero_edge_release",
		"plan.seam.capstone_orphan", "plan.seam.graph_unavailable",
		"plan.annotation.invalid", "plan.annotation.ambiguous_role",
		"plan.seam.external_prerequisite_untracked", "plan.seam.cross_release_dependency_missing",
		"plan.seam.prerequisite_task_missing", "plan.seam.cross_release_unavailable", "plan.membership.stale_text",
		"plan.seam.integration_unwired",
		"plan.hygiene.effort_estimate_missing",
		"plan.hygiene.high_priority_without_design",
	}
	rules := Rules()
	if len(rules) != len(wantIDs) {
		t.Errorf("registered rules = %d, want %d", len(rules), len(wantIDs))
	}
	known := make(map[RuleID]bool, len(rules))
	for i, id := range wantIDs {
		if i >= len(rules) {
			t.Errorf("missing rule %s", id)
			continue
		}
		rule := rules[i]
		want := Rule{ID: id, Severity: "INFO", Blocking: false, Source: "deterministic"}
		if rule != want {
			t.Errorf("rule %s = %+v, want %+v", id, rule, want)
		}
		if known[rule.ID] {
			t.Errorf("duplicate rule ID %s", rule.ID)
		}
		known[rule.ID] = true
		if got, ok := LookupRule(rule.ID); !ok || got != rule {
			t.Errorf("LookupRule(%s) = (%+v, %t), want (%+v, true)", rule.ID, got, ok, rule)
		}
	}
	if got, ok := LookupRule("plan.unknown"); ok || got != (Rule{}) {
		t.Errorf("LookupRule(plan.unknown) = (%+v, %t), want an empty rule and false", got, ok)
	}
	cases := Cases()
	ids := make(map[string]bool, len(cases))
	for _, c := range cases {
		if ids[c.ID] || c.ID == "" {
			t.Errorf("bad case ID %q", c.ID)
		}
		ids[c.ID] = true
		for _, f := range c.Want {
			if !known[f.RuleID] || strings.HasPrefix(string(f.RuleID), "plan.hygiene.") ||
				f.Severity != "INFO" || f.Blocking || f.Source != "deterministic" ||
				f.Message == "" || f.Recommendation == "" {
				t.Errorf("case %q has invalid expected finding %+v", c.ID, f)
			}
		}
	}
	original := Cases()
	cases[0].Graph.Tasks[0].Description = "changed"
	cases[0].Graph.Tasks[2].DependsOn[0] = "changed"
	cases[0].Want[0].SubjectTaskIDs[0] = "changed"
	cases[0].ID = "changed"
	if len(rules) > 0 {
		rules[0].Source = "changed"
	}
	for _, c := range cases {
		if c.ID == "integration_keyword_false_pass" {
			c.Graph.Tasks[0].Title = "changed"
			c.Want[0].SubjectTaskIDs[0] = "changed"
		}
		if len(c.Graph.TaskMemberships) > 0 {
			c.Graph.TaskMemberships["9"] = TaskMembership{}
		}
		if len(c.Graph.ReleaseEdges) > 0 {
			c.Graph.ReleaseEdges[0].DependsOnReleaseID = "changed"
		}
		if len(c.Graph.KnownReleaseIDs) > 0 {
			c.Graph.KnownReleaseIDs[0] = "changed"
		}
	}
	if !reflect.DeepEqual(Cases(), original) || (len(rules) > 0 && Rules()[0].Source != "deterministic") {
		t.Fatal("case or rule data leaked across calls")
	}
}

func TestIntegrationFindingsIgnoreTitles(t *testing.T) {
	for _, description := range []string{integrationMarker, ""} {
		graph := integrationKeywordGraph(description)
		want := Evaluate(graph)
		graph.Tasks = slices.Clone(graph.Tasks)
		for i := range graph.Tasks {
			graph.Tasks[i].Title = "Task " + graph.Tasks[i].ID
		}
		if got := Evaluate(graph); !slices.EqualFunc(got, want, equalFinding) {
			t.Errorf("renaming tasks in graph with description %q changed findings: got %+v, want %+v", description, got, want)
		}
	}
}

type conformanceProbe struct {
	skip           string
	fatals, errors []string
}

func (*conformanceProbe) Helper() {}
func (p *conformanceProbe) Run(name string, f func(ConformanceT)) bool {
	if name != p.skip {
		f(p)
	}
	return true
}
func (p *conformanceProbe) Errorf(format string, args ...any) {
	p.errors = append(p.errors, fmt.Sprintf(format, args...))
}
func (p *conformanceProbe) Fatalf(format string, args ...any) {
	p.fatals = append(p.fatals, fmt.Sprintf(format, args...))
}

func TestConformanceFailsClosed(t *testing.T) {
	noop := func(Graph) []Finding { return nil }
	for _, tc := range []struct {
		name  string
		cases []Case
		eval  func(Graph) []Finding
		want  string
	}{
		{"empty", nil, noop, "table is empty"},
		{"nil", []Case{{ID: "one"}}, nil, "evaluator is nil"},
		{"duplicate", []Case{{ID: "one"}, {ID: "one"}}, noop, `"one"`},
		{"empty ID", []Case{{}}, noop, "empty conformance case ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &conformanceProbe{}
			got := runConformance(p, tc.cases, tc.eval)
			if got != nil || len(p.fatals) != 1 || !strings.Contains(p.fatals[0], tc.want) {
				t.Fatalf("observations = %v, fatals = %v", got, p.fatals)
			}
		})
	}
	p := &conformanceProbe{skip: "missing"}
	got := runConformance(p, []Case{{ID: "present"}, {ID: "missing"}}, noop)
	if len(got) != 1 || len(p.errors) != 1 || !strings.Contains(p.errors[0], `"missing" was never executed`) {
		t.Fatalf("observations = %v, errors = %v", got, p.errors)
	}
}

func TestReleaseScopeFindingOrder(t *testing.T) {
	want := []Finding{
		wantsExternalPrerequisite("2", "7"),
		wantsCrossReleaseDependency("1", "8", "r", "s"),
		wantsCrossReleaseDependency("1", "9", "r", "s"),
		wantsCrossReleaseDependency("2", "9", "r", "s"),
	}
	for _, reverse := range []bool{false, true} {
		if got := Evaluate(orderedReleaseScopeGraph(reverse)); !slices.EqualFunc(got, want, equalFinding) {
			t.Errorf("findings (reordered=%t) = %+v, want %+v", reverse, got, want)
		}
	}
}

func orderedReleaseScopeGraph(reverse bool) Graph {
	g := releaseFixture("", "s", "9", "8", "9")
	g.TaskMemberships["8"] = TaskMembership{State: MembershipPresent, ReleaseID: "s"}
	g.TaskMemberships["7"] = TaskMembership{State: MembershipPresent, ReleaseID: "q"}
	g.Tasks[1].Description = "[[requires: 7]]"
	g.Tasks[1].DependsOn = []string{"9"}
	g.ReleaseEdges = []ReleaseEdge{
		{ReleaseID: "r", DependsOnReleaseID: "q"},
		{ReleaseID: "s", DependsOnReleaseID: "r"},
	}
	if reverse {
		g.TaskMemberships = map[string]TaskMembership{
			"7": g.TaskMemberships["7"], "8": g.TaskMemberships["8"], "9": g.TaskMemberships["9"],
		}
		slices.Reverse(g.Tasks[0].DependsOn)
		slices.Reverse(g.Tasks)
		slices.Reverse(g.ReleaseEdges)
	}
	return g
}
