package plangate

import "slices"

// Case holds a release graph and its expected findings.
type Case struct {
	ID    string
	Graph Graph
	Want  []Finding
}

// ConformanceT is the test surface needed by the shared case runner.
type ConformanceT interface {
	Helper()
	Run(string, func(ConformanceT)) bool
	Errorf(string, ...any)
	Fatalf(string, ...any)
}

// RunConformance runs every case and returns the observed findings by case ID.
func RunConformance(t ConformanceT, eval func(Graph) []Finding) map[string][]Finding {
	t.Helper()
	return runConformance(t, Cases(), eval)
}

func runConformance(t ConformanceT, cases []Case, eval func(Graph) []Finding) map[string][]Finding {
	t.Helper()
	if len(cases) == 0 {
		t.Fatalf("the conformance table is empty")
		return nil
	}
	if eval == nil {
		t.Fatalf("the conformance evaluator is nil")
		return nil
	}
	expected := make(map[string]struct{}, len(cases))
	for _, c := range cases {
		if _, duplicate := expected[c.ID]; duplicate || c.ID == "" {
			t.Fatalf("duplicate or empty conformance case ID %q", c.ID)
			return nil
		}
		expected[c.ID] = struct{}{}
	}

	observed := make(map[string][]Finding, len(cases))
	for _, c := range cases {
		t.Run(c.ID, func(st ConformanceT) {
			st.Helper()
			got := eval(c.Graph)
			observed[c.ID] = got
			if !slices.EqualFunc(c.Want, got, equalFinding) {
				st.Errorf("case %s: findings = %+v, want %+v", c.ID, got, c.Want)
			}
		})
	}
	for _, c := range cases {
		if _, ok := observed[c.ID]; !ok {
			t.Errorf("conformance case %q was never executed", c.ID)
		}
	}
	for id := range observed {
		if _, ok := expected[id]; !ok {
			t.Errorf("unexpected conformance case %q executed", id)
		}
	}
	return observed
}

func equalFinding(a, b Finding) bool {
	return a.RuleID == b.RuleID && a.Severity == b.Severity &&
		a.Blocking == b.Blocking && a.Source == b.Source &&
		slices.Equal(a.SubjectTaskIDs, b.SubjectTaskIDs) &&
		a.Message == b.Message && a.Recommendation == b.Recommendation
}
