package workflowstate

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Verdict excludes diagnostic prose and unrequested evaluator instrumentation.
// Required diagnostic fragments are checked separately inside the runner.
type Verdict struct{ Steps []Result }

// RunConformance owns the full case loop. A provider cannot select a subset.
func RunConformance(t ConformanceT, adapter Adapter) map[string]Verdict {
	t.Helper()
	return runCases(t, adapter, Cases(), CaseIDs())
}

func runCases(t ConformanceT, adapter Adapter, cases []Case, required []string) map[string]Verdict {
	t.Helper()
	if len(cases) == 0 {
		t.Fatalf("workflowstate conformance table is empty")
		return nil
	}
	if nilAdapter(adapter) {
		t.Fatalf("workflowstate conformance adapter is nil")
		return nil
	}
	caps := FullCapabilities()
	if provider, ok := adapter.(CapabilityProvider); ok {
		caps = provider.WorkflowStateCapabilities()
	}
	cases = selectExpectations(cases, caps)
	seen := make(map[string]bool)
	for _, c := range cases {
		if c.ID == "" || seen[c.ID] {
			t.Fatalf("workflowstate conformance blank or duplicate case ID %q", c.ID)
			return nil
		}
		seen[c.ID] = true
	}
	verdicts := make(map[string]Verdict, len(cases))
	for _, c := range cases {
		t.Run(c.ID, func(st ConformanceT) {
			st.Helper()
			got := adapter.Observe(st, c.Scenario)
			verdicts[c.ID] = normalize(got, c.Want)
			if len(got.Steps) != len(c.Want) {
				st.Errorf("case %s: observed %d steps, want %d", c.ID, len(got.Steps), len(c.Want))
			}
			for i, want := range c.Want {
				if i >= len(got.Steps) {
					break
				}
				actual := got.Steps[i]
				if !reflect.DeepEqual(clean(actual, want.CheckCounts), clean(want.Result, want.CheckCounts)) {
					st.Errorf("case %s step %d: got %+v, want %+v; %s; message: %s", c.ID, i, clean(actual, want.CheckCounts), clean(want.Result, want.CheckCounts), c.Why, actual.Message)
				}
				for _, fragment := range want.MessageContains {
					if !strings.Contains(actual.Message, fragment) {
						st.Errorf("case %s step %d: message %q lacks %q", c.ID, i, actual.Message, fragment)
					}
				}
			}
		})
	}
	for _, id := range required {
		if _, ok := verdicts[id]; !ok {
			t.Errorf("case %s was never executed", id)
		}
	}
	for id := range verdicts {
		if !containsID(required, id) {
			t.Errorf("unexpected executed case %s", id)
		}
	}
	return verdicts
}

func nilAdapter(a Adapter) bool {
	if a == nil {
		return true
	}
	v := reflect.ValueOf(a)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

func containsID(ids []string, id string) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func clean(r Result, counts bool) Result {
	r.Message = ""
	if !counts {
		r.Counts = Counts{}
	}
	return r
}

func normalize(observation Observation, wants []Expectation) Verdict {
	v := Verdict{Steps: make([]Result, len(observation.Steps))}
	for i, r := range observation.Steps {
		v.Steps[i] = clean(r, i < len(wants) && wants[i].CheckCounts)
	}
	return v
}

func CaseIDs() []string {
	cases := Cases()
	ids := make([]string, len(cases))
	for i, c := range cases {
		ids[i] = c.ID
	}
	return ids
}

func ExpectedVerdicts() map[string]Verdict {
	return ExpectedVerdictsForCapabilities(FullCapabilities())
}

// DiffVerdicts compares the union of IDs, so two disjoint maps cannot agree.
func DiffVerdicts(left, right map[string]Verdict) []string {
	ids := make(map[string]bool)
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
		switch {
		case !lok:
			diffs = append(diffs, "case "+id+": missing from left verdicts")
		case !rok:
			diffs = append(diffs, "case "+id+": missing from right verdicts")
		case !reflect.DeepEqual(l, r):
			diffs = append(diffs, fmt.Sprintf("case %s: left=%+v right=%+v", id, l, r))
		}
	}
	sort.Strings(diffs)
	return diffs
}

// ExpectedVerdictsForCapabilities returns suite-selected expectations for a
// declared provider. DiffVerdicts compares already-selected verdicts unchanged.
func ExpectedVerdictsForCapabilities(caps Capabilities) map[string]Verdict {
	out := make(map[string]Verdict)
	for _, c := range selectExpectations(Cases(), caps) {
		obs := Observation{}
		for _, want := range c.Want {
			obs.Steps = append(obs.Steps, want.Result)
		}
		out[c.ID] = normalize(obs, c.Want)
	}
	return out
}

// selectExpectations owns capability selection; adapters receive inputs only.
// Copy nested expectations/effects so selection never mutates a caller's table.
func selectExpectations(cases []Case, caps Capabilities) []Case {
	out := append([]Case(nil), cases...)
	for i, c := range cases {
		out[i].Want = append([]Expectation(nil), c.Want...)
		for j, want := range c.Want {
			r := &out[i].Want[j].Result
			if want.Result.Completion == nil {
				continue
			}
			effects := *want.Result.Completion
			r.Completion = &effects
			if !caps.WorkLog {
				effects.WorkDelta = 0
			}
			if !caps.AgentCounter {
				effects.CounterDelta = 0
			}
			if caps.CanonicalOnlyStatus && c.Scenario.Definition.Inline != nil {
				r.Status = completionProjection(c.Scenario.Definition.Inline, r.Status)
			}
		}
	}
	return out
}
