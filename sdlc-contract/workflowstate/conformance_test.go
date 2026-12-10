package workflowstate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type recordingT struct {
	messages []string
	swallow  bool
}

func (*recordingT) Helper() {}
func (t *recordingT) Run(_ string, f func(ConformanceT)) bool {
	if !t.swallow {
		f(t)
	}
	return len(t.messages) == 0
}
func (t *recordingT) Errorf(format string, args ...any) {
	t.messages = append(t.messages, fmt.Sprintf(format, args...))
}
func (t *recordingT) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(fatalMarker{})
}

type fatalMarker struct{}
type observedAdapter struct{ result Observation }

func (a *observedAdapter) Observe(ConformanceT, Scenario) Observation { return a.result }

func TestConformanceRejectsVacuity(t *testing.T) {
	base := Case{ID: "sentinel", Want: []Expectation{{Result: Result{Status: "claimed"}}}}
	var typedNil *observedAdapter
	for _, row := range []struct {
		name     string
		cases    []Case
		adapter  Adapter
		fragment string
	}{
		{"empty", nil, &observedAdapter{}, "empty"},
		{"nil", []Case{base}, nil, "nil"},
		{"typed-nil", []Case{base}, typedNil, "nil"},
		{"duplicate", []Case{base, base}, &observedAdapter{}, "duplicate"},
		{"blank", []Case{{}}, &observedAdapter{}, "blank"},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := &recordingT{}
			fatal := false
			func() {
				defer func() {
					if p := recover(); p != nil {
						if _, ok := p.(fatalMarker); !ok {
							panic(p)
						}
						fatal = true
					}
				}()
				runCases(recorder, row.adapter, row.cases, []string{"sentinel"})
			}()
			if !fatal || !strings.Contains(strings.Join(recorder.messages, "\n"), row.fragment) {
				t.Fatalf("missing fatal %q: %v", row.fragment, recorder.messages)
			}
		})
	}
}

func TestConformanceNamesMissingCallbacksAndIDs(t *testing.T) {
	for _, swallow := range []bool{false, true} {
		r := &recordingT{swallow: swallow}
		runCases(r, &observedAdapter{}, []Case{{ID: "executed"}}, []string{"executed", "missing"})
		message := strings.Join(r.messages, "\n")
		if !strings.Contains(message, "case missing was never executed") {
			t.Fatal(message)
		}
		if swallow && !strings.Contains(message, "case executed was never executed") {
			t.Fatal(message)
		}
	}
}

func TestConformanceComparesResultsCountsAndDiagnostics(t *testing.T) {
	c := Case{ID: "sentinel", Want: []Expectation{{Result: Result{Status: "claimed", Counts: Counts{Design: 1}}, CheckCounts: true, MessageContains: []string{"approved design"}}}}
	r := &recordingT{}
	runCases(r, &observedAdapter{Observation{Steps: []Result{{Status: "in_progress", Message: "unrelated"}}}}, []Case{c}, []string{c.ID})
	message := strings.Join(r.messages, "\n")
	if !strings.Contains(message, "case sentinel step 0: got") || !strings.Contains(message, `lacks "approved design"`) {
		t.Fatal(message)
	}
	r = &recordingT{}
	runCases(r, &observedAdapter{}, []Case{c}, []string{c.ID})
	if !strings.Contains(strings.Join(r.messages, "\n"), "observed 0 steps, want 1") {
		t.Fatal(r.messages)
	}
}

func TestConformanceVerdictsExcludeOnlyUncomparedFields(t *testing.T) {
	a := Observation{Steps: []Result{{Code: "INVALID", Message: "one", Counts: Counts{Design: 1}}}}
	b := Observation{Steps: []Result{{Code: "INVALID", Message: "two", Counts: Counts{Design: 2}}}}
	if !reflect.DeepEqual(normalize(a, []Expectation{{}}), normalize(b, []Expectation{{}})) {
		t.Fatal("uncompared instrumentation or prose leaked into verdict")
	}
	if reflect.DeepEqual(normalize(a, []Expectation{{CheckCounts: true}}), normalize(b, []Expectation{{CheckCounts: true}})) {
		t.Fatal("compared counts lost")
	}
	left := map[string]Verdict{"only-left": {}, "changed": normalize(a, []Expectation{{CheckCounts: true}})}
	right := map[string]Verdict{"only-right": {}, "changed": normalize(b, []Expectation{{CheckCounts: true}})}
	diffs := DiffVerdicts(left, right)
	if len(diffs) != 3 || !strings.Contains(diffs[0], "changed") || !strings.Contains(diffs[1], "only-left") || !strings.Contains(diffs[2], "only-right") {
		t.Fatal(diffs)
	}
}

func TestCaseInventoryAndFreshNestedData(t *testing.T) {
	changed := Cases()
	// Freeze the witness independently: a shared map must not mutate both
	// the subject and the expected snapshot and thereby hide an allocation bug.
	raw, err := json.Marshal(Cases())
	if err != nil {
		t.Fatal(err)
	}
	var before []Case
	if err := json.Unmarshal(raw, &before); err != nil {
		t.Fatal(err)
	}
	const existingCases = 85
	want := existingCases + len(releaseAdmissionCases())
	if len(before) != want || len(ExpectedVerdicts()) != want {
		t.Fatalf("inventory has %d cases and %d verdicts, want %d", len(before), len(ExpectedVerdicts()), want)
	}
	ids := make(map[string]bool)
	for _, c := range before {
		if c.ID == "" || ids[c.ID] || len(c.SourceTests) == 0 || len(c.Want) != len(c.Scenario.Operations) {
			t.Fatalf("invalid case %+v", c)
		}
		ids[c.ID] = true
		for _, source := range c.SourceTests {
			if !strings.Contains(source, "_test.go :: Test") {
				t.Fatalf("missing source test citation: %s", source)
			}
		}
	}
	mutateStrings(reflect.ValueOf(changed))
	if !reflect.DeepEqual(Cases(), before) {
		t.Fatal("mutating one case inventory poisoned subsequent fixtures")
	}
}

func mutateStrings(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			mutateStrings(v.Elem())
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			value := reflect.New(v.Type().Elem()).Elem()
			value.Set(v.MapIndex(key))
			mutateStrings(value)
			v.SetMapIndex(key, value)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			mutateStrings(v.Index(i))
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			mutateStrings(v.Field(i))
		}
	case reflect.String:
		if v.CanSet() {
			v.SetString("mutated")
		}
	}
}

func TestConformanceCompletionObservations(t *testing.T) {
	c := Case{ID: "completion-effects", Want: []Expectation{{Result: Result{Status: "delivered", Completion: &CompletionEffects{HistoryDelta: 1, Candidates: []string{"delivered"}, LegalEntryStates: []string{"processing"}}}}}}
	recorder := &recordingT{}
	runCases(recorder, &observedAdapter{Observation{Steps: []Result{{Status: "delivered", Completion: &CompletionEffects{}}}}}, []Case{c}, []string{c.ID})
	if !strings.Contains(strings.Join(recorder.messages, "\n"), "case completion-effects step 0: got") {
		t.Fatal("completion candidate/effect observations were not compared")
	}
}
