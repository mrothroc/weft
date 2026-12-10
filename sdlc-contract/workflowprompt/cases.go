// Package workflowprompt publishes prompt conformance cases, not a renderer.
package workflowprompt

const (
	Attestation = "review:design-attestation-v1"
	NoChange    = "run-evidence:no-change-v1"
)

// Scenario contains inputs only. Providers render their real workflow from them.
// GateCapabilities names the declarations of the selected evaluator per gate;
// OtherCapabilities belongs to a superseded evaluator and must not contribute.
type Scenario struct {
	State                string
	TaskID               string
	Managed              bool
	ProviderCapabilities map[string][]string
	GateCapabilities     map[string][]string
	OtherCapabilities    map[string][]string
	Mode                 string
}

type Case struct {
	ID       string
	Scenario Scenario
}
type expectation struct {
	attest, commit, noChange bool
	deliveries               int
}
type tableRow struct {
	Case
	want expectation
}

func table() []tableRow {
	var rows []tableRow
	add := func(id, state string, managed, attest, validator bool, mode string, count int) {
		s := Scenario{State: state, TaskID: "prompt-fixture", Managed: managed, Mode: mode,
			ProviderCapabilities: map[string][]string{"daemon": {}},
			GateCapabilities:     map[string][]string{"verification": {}, "acceptance_check": {}}}
		if attest {
			s.ProviderCapabilities["daemon"] = []string{Attestation}
		}
		if validator {
			for key := range s.GateCapabilities {
				s.GateCapabilities[key] = []string{NoChange}
			}
		}
		rows = append(rows, tableRow{Case{id, s}, expectation{attest, managed, managed && validator, count}})
	}
	for _, state := range []string{"needs_design", "in_progress", "implement_design"} {
		add("all-supported/"+state, state, true, true, true, "initial", 1)
		add("no-features/"+state, state, false, false, false, "initial", 1)
		add("local-nonmanaged/"+state, state, false, true, true, "initial", 1)
		add("validator-only-nonmanaged/"+state, state, false, false, true, "initial", 1)
		add("attest-only-nonmanaged/"+state, state, false, true, false, "initial", 1)
		add("named-result-no-attest/"+state, state, true, false, true, "initial", 1)
		add("managed-no-validator/"+state, state, true, true, false, "initial", 1)
		add("provider-free-named-result/"+state, state, true, false, false, "initial", 1)
	}
	add("independent-review/design_ready", "design_ready", false, true, false, "initial", 1)
	for _, mode := range []string{"retry", "auto-rewind", "redispatch"} {
		add("all-supported/"+mode, "in_progress", true, true, true, mode, 2)
		add("no-features/"+mode, "in_progress", false, false, false, mode, 2)
	}
	for _, id := range []string{"superseded-validator", "review-fallback", "local-override"} {
		add(id, "in_progress", true, false, false, "initial", 1)
		rows[len(rows)-1].Scenario.OtherCapabilities = map[string][]string{"verification": {NoChange}, "acceptance_check": {NoChange}}
	}
	add("mixed-validator-support", "in_progress", true, false, true, "initial", 1)
	rows[len(rows)-1].Scenario.GateCapabilities["verification"] = nil
	rows[len(rows)-1].want.noChange = false
	return rows
}

// Cases returns fresh input maps/slices; it exposes no expected prompt text.
func Cases() []Case {
	rows := table()
	out := make([]Case, len(rows))
	for i, r := range rows {
		out[i] = r.Case
	}
	return out
}
func CaseIDs() []string {
	rows := table()
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}
