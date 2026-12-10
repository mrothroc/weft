package workspacescope

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

type testT struct{ *testing.T }

func (t testT) Run(name string, f func(ConformanceT)) bool {
	return t.T.Run(name, func(s *testing.T) { f(testT{s}) })
}

func evaluate(c Case) Result {
	return Resolve(c.Request, func() (Workspace, error) {
		if c.ContextError {
			return Workspace{}, errors.New("unavailable")
		}
		return c.Workspace, nil
	})
}

func TestResolverConformance(t *testing.T) {
	got := RunConformance(testT{t}, evaluate)
	if diff := DiffVerdicts(got, ExpectedVerdicts()); len(diff) != 0 {
		t.Fatal(diff)
	}
	required := []string{"bound", "unbound", "explicit-beats-workspace", "all-projects", "linked-worktree", "detached-worktree", "multi-project", "zero-project", "blank-assignment", "noncanonical-assignment"}
	for _, id := range required {
		if _, ok := got[id]; !ok {
			t.Errorf("missing required case %s", id)
		}
	}
}

type recordingT struct {
	failures []string
	runs     []string
}

func (*recordingT) Helper() {}
func (t *recordingT) Run(name string, f func(ConformanceT)) bool {
	t.runs = append(t.runs, name)
	n := len(t.failures)
	f(t)
	return n == len(t.failures)
}
func (t *recordingT) Errorf(f string, a ...any) {
	t.failures = append(t.failures, fmt.Sprintf(f, a...))
}
func (t *recordingT) Fatalf(f string, a ...any) { t.Errorf(f, a...) }
func TestConformanceRejectsWrongAdapter(t *testing.T) {
	recorder := &recordingT{}
	RunConformance(recorder, func(c Case) Result {
		if c.ID == "explicit-beats-workspace" {
			c.Request.ProjectID = nil
		}
		return evaluate(c)
	})
	if !strings.Contains(strings.Join(recorder.failures, "\n"), "explicit-beats-workspace") {
		t.Fatalf("wrong adapter escaped: %v", recorder.failures)
	}
	if len(recorder.runs) != len(Cases()) {
		t.Fatalf("ran %d of %d cases", len(recorder.runs), len(Cases()))
	}
}
func TestConformanceRejectsNilAndMissingVerdicts(t *testing.T) {
	recorder := &recordingT{}
	RunConformance(recorder, nil)
	if len(recorder.failures) == 0 {
		t.Fatal("nil evaluator accepted")
	}
	if len(DiffVerdicts(nil, ExpectedVerdicts())) != len(Cases()) {
		t.Fatal("missing cases accepted")
	}
}
func TestResolveExplicitBypassesContext(t *testing.T) {
	id := "p2"
	got := Resolve(Request{ProjectID: &id}, func() (Workspace, error) { t.Fatal("explicit scope read context"); return Workspace{}, nil })
	if got.Source != "explicit" || strings.Join(got.ProjectIDs, ",") != "p2" {
		t.Fatalf("%+v", got)
	}
	got = Resolve(Request{AllProjects: true}, nil)
	if got.Source != "all" || !got.AllProjects {
		t.Fatalf("%+v", got)
	}
}
func TestResolveDoesNotMutateMembership(t *testing.T) {
	ids := []string{"p2", "p1", "p2"}
	got := Resolve(Request{}, func() (Workspace, error) { return Workspace{ID: "w", Name: "main", ProjectIDs: ids}, nil })
	if strings.Join(got.ProjectIDs, ",") != "p1,p2" || strings.Join(ids, ",") != "p2,p1,p2" {
		t.Fatalf("got=%+v input=%v", got, ids)
	}
}

func TestAssignmentCanonicalIdentity(t *testing.T) {
	for _, id := range []string{"", "  ", " p1", "p1\t"} {
		t.Run(fmt.Sprintf("%q", id), func(t *testing.T) {
			got := Resolve(Request{}, func() (Workspace, error) { return Workspace{ID: "w", ProjectIDs: []string{id}}, nil })
			if got.Code != ContextCode || got.Message != "Workspace contains an invalid project assignment." {
				t.Fatalf("noncanonical assignment %q: %+v", id, got)
			}
		})
	}
}
