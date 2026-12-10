package workspacescope

import (
	"slices"
	"strings"
	"testing"
)

// modelReadAdapter is a data-only test double for exercising the runner itself.
// Provider conformance must materialize rows and execute its real read boundary.
func modelReadAdapter(c ReadCase) ReadResult {
	result := Resolve(c.Scope.Request, func() (Workspace, error) { return c.Scope.Workspace, nil })
	out := ReadResult{Scope: result}
	if result.Code != "" {
		return out
	}
	for _, row := range c.Rows {
		owner := row.Ownership
		assigned := owner.Present && owner.Value != nil && *owner.Value != "" && (!row.ParentBacked || owner.ParentPresent)
		if result.AllProjects || (assigned && slices.Contains(result.ProjectIDs, *owner.Value)) {
			out.IDs = append(out.IDs, row.ID)
		}
	}
	return out
}

func TestReadConformance(t *testing.T) {
	got := RunReadConformance(testT{t}, func(_ ConformanceT, c ReadCase) ReadResult { return modelReadAdapter(c) })
	if diff := DiffReadVerdicts(got, ExpectedReadVerdicts()); len(diff) != 0 {
		t.Fatal(diff)
	}
	for _, surface := range ReadSurfaces() {
		for _, variant := range []string{"ownership-absent", "ownership-null", "ownership-empty", "ownership-assigned-control"} {
			for _, source := range []string{"workspace", "explicit", "all"} {
				id := surface.Entity + "." + surface.Action + "/" + variant + "/" + source
				if _, ok := got[id]; !ok {
					t.Errorf("missing %s", id)
				}
			}
		}
	}
}

func TestReadConformanceRejectsWrongAdapters(t *testing.T) {
	for _, fault := range []string{"drops-scope", "drops-null", "drops-echo"} {
		t.Run(fault, func(t *testing.T) {
			recorder := &recordingT{}
			RunReadConformance(recorder, func(_ ConformanceT, c ReadCase) ReadResult {
				actual := modelReadAdapter(c)
				switch fault {
				case "drops-scope":
					if actual.Scope.Code == "" {
						actual.IDs = nil
						for _, row := range c.Rows {
							actual.IDs = append(actual.IDs, row.ID)
						}
					}
				case "drops-null":
					if strings.Contains(c.ID, "ownership-null/all") {
						actual.IDs = slices.DeleteFunc(actual.IDs, func(id string) bool { return id == "candidate" })
					}
				case "drops-echo":
					actual.Scope.Source = ""
				}
				return actual
			})
			if len(recorder.failures) == 0 {
				t.Fatal("wrong read adapter escaped")
			}
			if len(recorder.runs) != len(ReadCases()) {
				t.Fatalf("only ran %d cases", len(recorder.runs))
			}
		})
	}
}

func TestReadConformanceAbsentNullParity(t *testing.T) {
	verdicts := ExpectedReadVerdicts()
	for id, v := range verdicts {
		if strings.Contains(id, "ownership-absent/") {
			if other := verdicts[strings.Replace(id, "ownership-absent/", "ownership-null/", 1)]; v != other {
				t.Fatalf("absent and NULL differ: %s: %+v vs %+v", id, v, other)
			}
		}
	}
	recorder := &recordingT{}
	RunReadConformance(recorder, nil)
	if len(recorder.failures) == 0 || len(DiffReadVerdicts(nil, verdicts)) != len(verdicts) {
		t.Fatal("missing runner/verdicts accepted")
	}
}

func TestReadConformanceCaseContext(t *testing.T) {
	active := 0
	root := testT{t}
	got := RunReadConformance(root, func(ct ConformanceT, c ReadCase) ReadResult {
		child := ct.(testT).T
		if child == t {
			t.Fatal("evaluator received root context")
		}
		active++
		if active != 1 {
			child.Fatalf("previous case cleanup pending: %d", active)
		}
		child.Cleanup(func() { active-- })
		return modelReadAdapter(c)
	})
	if active != 0 || len(got) != len(ReadCases()) {
		t.Fatalf("case lifecycle incomplete: active=%d cases=%d", active, len(got))
	}
}
