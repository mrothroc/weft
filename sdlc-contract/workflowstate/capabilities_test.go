package workflowstate

import (
	"reflect"
	"testing"
)

type declaredAdapter struct {
	observedAdapter
	caps Capabilities
}

func (a *declaredAdapter) WorkflowStateCapabilities() Capabilities { return a.caps }

func TestCapabilitySelection(t *testing.T) {
	for bits := 0; bits < 8; bits++ {
		caps := Capabilities{CanonicalOnlyStatus: bits&1 != 0, WorkLog: bits&2 != 0, AgentCounter: bits&4 != 0}
		t.Run(fmtCaps(bits), func(t *testing.T) {
			// Literal observations: selection must not obtain these from expected verdicts.
			status := "shipped"
			if caps.CanonicalOnlyStatus {
				status = "completed"
			}
			work, counter := 0, 0
			if caps.WorkLog {
				work = 1
			}
			if caps.AgentCounter {
				counter = 1
			}
			result := Result{Status: status, RecordedState: "shipped", ProcessName: "delivery", Completion: &CompletionEffects{HistoryDelta: 1, WorkDelta: work, CounterDelta: counter, Completed: true}}
			var c Case
			for _, candidate := range Cases() {
				if candidate.ID == "complete-custom-processing" {
					c = candidate
				}
			}
			run := func(r Result) []string {
				recorder := &recordingT{}
				runCases(recorder, &declaredAdapter{observedAdapter{Observation{Steps: []Result{r}}}, caps}, []Case{c}, []string{c.ID})
				return recorder.messages
			}
			if messages := run(result); len(messages) != 0 {
				t.Fatalf("valid capabilities rejected: %v", messages)
			}
			mutations := map[string]func(*Result){
				"status":         func(r *Result) { r.Status = "wrong" },
				"recorded-state": func(r *Result) { r.RecordedState = "delivered" },
				"history":        func(r *Result) { r.Completion.HistoryDelta = 0 },
				"timestamp":      func(r *Result) { r.Completion.Completed = false },
				"claim":          func(r *Result) { r.Owner = "owner" },
				"work-log":       func(r *Result) { r.Completion.WorkDelta = 1 - work },
				"agent-counter":  func(r *Result) { r.Completion.CounterDelta = 1 - counter },
			}
			for name, mutate := range mutations {
				t.Run(name, func(t *testing.T) {
					broken := result
					effects := *result.Completion
					broken.Completion = &effects
					mutate(&broken)
					if len(run(broken)) == 0 {
						t.Fatal("incorrect observation accepted")
					}
				})
			}
			want := ExpectedVerdictsForCapabilities(caps)[c.ID].Steps[0]
			if !reflect.DeepEqual(want, result) {
				t.Fatalf("expected verdict disagrees: %+v", want)
			}
		})
	}
}

func fmtCaps(bits int) string {
	return []string{"none", "canonical", "work", "canonical-work", "counter", "canonical-counter", "full", "canonical-full"}[bits]
}

func TestUndeclaredCapabilitiesRemainFull(t *testing.T) {
	caps := FullCapabilities()
	if caps.CanonicalOnlyStatus || !caps.WorkLog || !caps.AgentCounter {
		t.Fatal(caps)
	}
	if !reflect.DeepEqual(ExpectedVerdicts(), ExpectedVerdictsForCapabilities(caps)) {
		t.Fatal("default expectations changed")
	}
	c := completionCase("default", completionDefinition("processing", "shipped"), "processing", nil, "shipped", "", nil, nil)
	full := Result{Status: "shipped", RecordedState: "shipped", ProcessName: "delivery", Completion: &CompletionEffects{HistoryDelta: 1, WorkDelta: 1, CounterDelta: 1, Completed: true}}
	for _, adapter := range []Adapter{&observedAdapter{Observation{Steps: []Result{full}}}, &declaredAdapter{observedAdapter{Observation{Steps: []Result{full}}}, caps}} {
		r := &recordingT{}
		runCases(r, adapter, []Case{c}, []string{c.ID})
		if len(r.messages) != 0 {
			t.Fatal(r.messages)
		}
	}
}

func TestUndeclaredRejectsReducedObservations(t *testing.T) {
	c := completionCase("default", completionDefinition("processing", "shipped"), "processing", nil, "shipped", "", nil, nil)
	for _, field := range []string{"status", "work", "counter", "recorded"} {
		t.Run(field, func(t *testing.T) {
			result := Result{Status: "shipped", RecordedState: "shipped", ProcessName: "delivery", Completion: &CompletionEffects{HistoryDelta: 1, WorkDelta: 1, CounterDelta: 1, Completed: true}}
			switch field {
			case "status":
				result.Status = "completed"
			case "work":
				result.Completion.WorkDelta = 0
			case "counter":
				result.Completion.CounterDelta = 0
			case "recorded":
				result.RecordedState = ""
			}
			r := &recordingT{}
			runCases(r, &observedAdapter{Observation{Steps: []Result{result}}}, []Case{c}, []string{c.ID})
			if len(r.messages) == 0 {
				t.Fatal("undeclared provider lost full expectations")
			}
		})
	}
}

func TestCapabilityProjectionRefusalsRetriesAndIsolation(t *testing.T) {
	caps := Capabilities{CanonicalOnlyStatus: true}
	wants := ExpectedVerdictsForCapabilities(caps)
	for _, row := range []struct {
		id               string
		step             int
		status, recorded string
	}{
		{"complete-failure-only", 0, "in_progress", "processing"},
		{"complete-custom-entry-advice", 0, "waiting_for_human", "parked"},
		{"complete-failure-terminal-retry", 1, "cancelled", "aborted"},
		{"complete-retry-custom-equal", 1, "completed", "delivered"},
		{"complete-terminal-different-success", 1, "completed", "delivered"},
		{"complete-unknown-source", 0, "unknown", "unknown"},
	} {
		r := wants[row.id].Steps[row.step]
		if r.Status != row.status || r.RecordedState != row.recorded || r.Completion.WorkDelta != 0 || r.Completion.CounterDelta != 0 {
			t.Errorf("%s step %d: %+v", row.id, row.step, r)
		}
	}
	cases := Cases()
	before := Cases()
	selected := selectExpectations(cases, caps)
	for i, c := range selected {
		if len(c.Want) > 0 && c.Want[0].Result.Completion != nil {
			c.Want[0].Result.Completion.WorkDelta = 99
		} else if !reflect.DeepEqual(c, before[i]) {
			t.Errorf("non-completion case %s changed", c.ID)
		}
	}
	if !reflect.DeepEqual(cases, before) {
		t.Fatal("capability selection mutated the full-capability corpus")
	}
	// An explicit projection takes precedence over the structural terminal projection.
	c := completionCase("projection", completionDefinition("processing", "shipped"), "processing", nil, "shipped", "", nil, nil)
	c.Scenario.Definition.Inline.States[5].StatusProjection = "cancelled"
	got := selectExpectations([]Case{c}, caps)[0].Want[0].Result
	if got.Status != "cancelled" || got.RecordedState != "shipped" {
		t.Fatalf("explicit projection lost: %+v", got)
	}
}
