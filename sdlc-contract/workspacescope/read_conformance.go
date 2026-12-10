package workspacescope

import (
	"sort"
	"strings"
)

// ReadSurface names a public plugin read. Providers translate it to their own
// protocol; the runner has no transport, filesystem or provider dependencies.
type ReadSurface struct{ Entity, Action string }

func ReadSurfaces() []ReadSurface {
	return []ReadSurface{{"releases", "list"}, {"tasks", "list"}, {"epics", "list"}, {"journeys", "list"}, {"designs", "list"}, {"decisions", "list"}, {"decisions", "search"}, {"knowledge", "search"}}
}

// Ownership describes EFFECTIVE row ownership, after parent lookup where needed.
// Present=false and Present=true/Value=nil independently represent absent and
// explicit NULL ownership. Both mean unassigned, as does an empty legacy ID.
type Ownership struct {
	Present       bool
	Value         *string
	ParentPresent bool
}

type ReadRow struct {
	ID           string
	Ownership    Ownership
	ParentBacked bool
}

type ReadCase struct {
	ID      string
	Surface ReadSurface
	Scope   Case
	Rows    []ReadRow
	Want    ReadResult
}

// ReadResult is measured from actual returned rows and applied_filters (or the
// actual structured refusal). Adapters must translate physical IDs to logical
// fixture IDs, never manufacture expected verdicts or post-filter returned rows.
type ReadResult struct {
	IDs   []string
	Scope Result
}

// ReadCases pins row visibility separately from scope selection. Worktree and
// context-provider fault topology remains in RunConformance and provider e2e;
// this corpus exercises actual read boundaries and ownership representation.
func ReadCases() []ReadCase {
	var out []ReadCase
	p1, p2, p3, empty := "p1", "p2", "p3", ""
	for _, surface := range ReadSurfaces() {
		parent := surface.Entity == "journeys" || surface.Entity == "designs"
		rows := []ReadRow{
			{"r1", Ownership{true, &p1, true}, parent},
			{"r2", Ownership{true, &p2, true}, parent},
			{"r3", Ownership{true, &p3, true}, parent},
		}
		for _, c := range Cases() {
			ids, ok := map[string][]string{
				"bound": {"r1"}, "unbound": {}, "explicit-beats-workspace": {"r2"}, "all-projects": {"r1", "r2", "r3"},
				"multi-project": {"r1", "r2"}, "zero-project": {}, "missing-workspace": {}, "conflicting-flags": {}, "blank-explicit": {},
			}[c.ID]
			if !ok {
				continue
			}
			out = append(out, ReadCase{ID: surface.Entity + "." + surface.Action + "/" + c.ID, Surface: surface, Scope: c, Rows: rows, Want: ReadResult{IDs: ids, Scope: c.Want}})
		}
		variants := []struct {
			name  string
			owner Ownership
		}{
			{"ownership-absent", Ownership{false, nil, true}},
			{"ownership-null", Ownership{true, nil, true}},
			{"ownership-empty", Ownership{true, &empty, true}},
			{"ownership-assigned-control", Ownership{true, &p1, true}},
		}
		if parent {
			variants = append(variants, struct {
				name  string
				owner Ownership
			}{"ownership-parent-absent", Ownership{true, &p1, false}})
		}
		for _, variant := range variants {
			fixture := append(append([]ReadRow(nil), rows...), ReadRow{"candidate", variant.owner, parent})
			for _, source := range []string{"workspace", "explicit", "all"} {
				c := Case{Bound: true, Workspace: Workspace{ID: "w1", Name: "main", ProjectIDs: []string{"p1"}}}
				want := Result{ProjectIDs: []string{"p1"}, Source: source, WorkspaceID: "w1", WorkspaceName: "main"}
				ids := []string{"r1"}
				switch source {
				case "explicit":
					c.Request.ProjectID = &p1
					want.WorkspaceID = ""
					want.WorkspaceName = ""
				case "all":
					c.Request.AllProjects = true
					want = Result{ProjectIDs: []string{}, AllProjects: true, Source: "all"}
					ids = []string{"r1", "r2", "r3", "candidate"}
				}
				if source != "all" && variant.name == "ownership-assigned-control" {
					ids = append(ids, "candidate")
				}
				out = append(out, ReadCase{ID: surface.Entity + "." + surface.Action + "/" + variant.name + "/" + source, Surface: surface, Scope: c, Rows: fixture, Want: ReadResult{IDs: ids, Scope: want}})
			}
		}
	}
	return out
}

// ReadVerdict is comparable and retains duplicate row IDs, so duplicate or
// foreign rows cannot be hidden by set normalization.
type ReadVerdict struct {
	Scope Verdict
	IDs   string
}

func readVerdict(r ReadResult) ReadVerdict {
	ids := append([]string(nil), r.IDs...)
	sort.Strings(ids)
	return ReadVerdict{verdict(r.Scope), strings.Join(ids, "\x00")}
}

// RunReadConformance passes the case context to eval so provider fixtures and
// cleanup belong to that case.
func RunReadConformance(t ConformanceT, eval func(ConformanceT, ReadCase) ReadResult) map[string]ReadVerdict {
	t.Helper()
	if eval == nil {
		t.Fatalf("nil read conformance evaluator")
		return nil
	}
	cases := ReadCases()
	got := make(map[string]ReadVerdict, len(cases))
	for _, c := range cases {
		t.Run(c.ID, func(st ConformanceT) {
			actual := eval(st, c)
			got[c.ID] = readVerdict(actual)
			if got[c.ID] != readVerdict(c.Want) {
				st.Errorf("case %s: read verdict=%+v want=%+v", c.ID, got[c.ID], readVerdict(c.Want))
			}
			if c.Want.Scope.Message != "" && actual.Scope.Message != c.Want.Scope.Message {
				st.Errorf("case %s: refusal message=%q want=%q", c.ID, actual.Scope.Message, c.Want.Scope.Message)
			}
			if actual.Scope.Code != "" && actual.Scope.Message == "" {
				st.Errorf("case %s: refusal message is empty", c.ID)
			}
		})
	}
	for _, c := range cases {
		if _, ok := got[c.ID]; !ok {
			t.Errorf("read conformance case %s was never executed", c.ID)
		}
	}
	return got
}

func ExpectedReadVerdicts() map[string]ReadVerdict {
	out := map[string]ReadVerdict{}
	for _, c := range ReadCases() {
		out[c.ID] = readVerdict(c.Want)
	}
	return out
}

func DiffReadVerdicts(left, right map[string]ReadVerdict) []string {
	ids := map[string]bool{}
	for id := range left {
		ids[id] = true
	}
	for id := range right {
		ids[id] = true
	}
	var out []string
	for id := range ids {
		l, lok := left[id]
		r, rok := right[id]
		if !lok || !rok || l != r {
			out = append(out, "case "+id+": missing or different read verdict")
		}
	}
	sort.Strings(out)
	return out
}
