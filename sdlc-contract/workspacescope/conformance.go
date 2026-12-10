package workspacescope

import (
	"sort"
	"strings"
)

// ConformanceT permits the shared runner to own iteration without importing testing.
// Run must execute its callback synchronously and sequentially, completing it
// before returning. Adapters and evaluators must not dispatch parallel subtests;
// both runners collect verdicts and check completeness before they return.
type ConformanceT interface {
	Helper()
	Run(string, func(ConformanceT)) bool
	Errorf(string, ...any)
	Fatalf(string, ...any)
}

// Case describes provider-independent fixture facts. Topology is main, linked,
// or detached; the adapter must materialize the appropriate provider context.
// Logical project IDs may be translated to provider IDs by an adapter.
type Case struct {
	ID           string
	Request      Request
	Bound        bool
	Workspace    Workspace
	Topology     string
	ContextError bool
	Want         Result
}

// Cases returns a fresh corpus, including independent normative expectations.
func Cases() []Case {
	p2 := "p2"
	blank := ""
	ws := Workspace{ID: "w1", Name: "main", ProjectIDs: []string{"p1"}}
	scoped := Result{ProjectIDs: []string{"p1"}, Source: "workspace", WorkspaceID: "w1", WorkspaceName: "main"}
	refused := Result{Code: RequiredCode, Message: RequiredMessage}
	return []Case{
		{ID: "bound", Bound: true, Workspace: ws, Topology: "main", Want: scoped},
		{ID: "unbound", Topology: "main", Want: refused},
		{ID: "explicit-beats-workspace", Bound: true, Workspace: ws, Request: Request{ProjectID: &p2}, Want: Result{ProjectIDs: []string{"p2"}, Source: "explicit"}},
		{ID: "all-projects", Bound: true, Workspace: ws, Request: Request{AllProjects: true}, Want: Result{ProjectIDs: []string{}, AllProjects: true, Source: "all"}},
		{ID: "linked-worktree", Bound: true, Workspace: ws, Topology: "linked", Want: scoped},
		{ID: "detached-worktree", Bound: true, Workspace: ws, Topology: "detached", Want: scoped},
		{ID: "multi-project", Bound: true, Workspace: Workspace{ID: "w1", Name: "main", ProjectIDs: []string{"p2", "p1", "p2"}}, Want: Result{ProjectIDs: []string{"p1", "p2"}, Source: "workspace", WorkspaceID: "w1", WorkspaceName: "main"}},
		{ID: "blank-assignment", Bound: true, Workspace: Workspace{ID: "w1", Name: "main", ProjectIDs: []string{" "}}, Want: Result{Code: ContextCode, Message: "Workspace contains an invalid project assignment."}},
		{ID: "noncanonical-assignment", Bound: true, Workspace: Workspace{ID: "w1", Name: "main", ProjectIDs: []string{" p1 "}}, Want: Result{Code: ContextCode, Message: "Workspace contains an invalid project assignment."}},
		{ID: "zero-project", Bound: true, Workspace: Workspace{ID: "w1", Name: "main"}, Want: refused},
		{ID: "missing-workspace", Bound: true, Want: refused},
		{ID: "conflicting-flags", Bound: true, Workspace: ws, Request: Request{ProjectID: &p2, AllProjects: true}, Want: Result{Code: InvalidCode, Message: "Use either --project-id or --all-projects, not both."}},
		{ID: "blank-explicit", Request: Request{ProjectID: &blank}, Want: Result{Code: InvalidCode, Message: "--project-id must be non-empty."}},
		{ID: "context-error", ContextError: true, Want: Result{Code: ContextCode}},
		{ID: "explicit-bypasses-context", ContextError: true, Request: Request{ProjectID: &p2}, Want: Result{ProjectIDs: []string{"p2"}, Source: "explicit"}},
		{ID: "all-bypasses-context", ContextError: true, Request: Request{AllProjects: true}, Want: Result{ProjectIDs: []string{}, AllProjects: true, Source: "all"}},
	}
}

// Verdict retains all scope distinctions in a comparable cross-provider value.
type Verdict struct {
	Code          string
	Source        string
	Projects      string
	AllProjects   bool
	WorkspaceID   string
	WorkspaceName string
}

func verdict(r Result) Verdict {
	return Verdict{r.Code, r.Source, strings.Join(r.ProjectIDs, "\x00"), r.AllProjects, r.WorkspaceID, r.WorkspaceName}
}

// RunConformance runs every case and checks results independently of the adapter.
func RunConformance(t ConformanceT, eval func(Case) Result) map[string]Verdict {
	t.Helper()
	cases := Cases()
	if len(cases) == 0 || eval == nil {
		t.Fatalf("empty conformance corpus or nil evaluator")
		return nil
	}
	got := make(map[string]Verdict, len(cases))
	for _, c := range cases {
		t.Run(c.ID, func(st ConformanceT) {
			r := eval(c)
			got[c.ID] = verdict(r)
			if got[c.ID] != verdict(c.Want) {
				st.Errorf("case %s: verdict = %+v, want %+v", c.ID, got[c.ID], verdict(c.Want))
			}
			if c.Want.Message != "" && r.Message != c.Want.Message {
				st.Errorf("case %s: message = %q, want %q", c.ID, r.Message, c.Want.Message)
			}
			if r.Code != "" && r.Message == "" {
				st.Errorf("case %s: refusal message is empty", c.ID)
			}
		})
	}
	for _, c := range cases {
		if _, ok := got[c.ID]; !ok {
			t.Errorf("conformance case %s was never executed", c.ID)
		}
	}
	return got
}

// ExpectedVerdicts is the normative corpus, not the result of calling Resolve.
func ExpectedVerdicts() map[string]Verdict {
	out := map[string]Verdict{}
	for _, c := range Cases() {
		out[c.ID] = verdict(c.Want)
	}
	return out
}

// DiffVerdicts compares the union of case IDs, including omissions on either side.
func DiffVerdicts(left, right map[string]Verdict) []string {
	ids := map[string]bool{}
	for id := range left {
		ids[id] = true
	}
	for id := range right {
		ids[id] = true
	}
	var diffs []string
	for id := range ids {
		l, lok := left[id]
		r, rok := right[id]
		if !lok || !rok || l != r {
			diffs = append(diffs, "case "+id+": missing or different verdict")
		}
	}
	sort.Strings(diffs)
	return diffs
}
