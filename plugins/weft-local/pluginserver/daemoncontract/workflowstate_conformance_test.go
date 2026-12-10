package daemoncontract_test

import (
	"testing"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/model"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
	"wefthq.dev/weft/sdlc-contract/workflowstate"
)

type workflowConformanceT struct{ *testing.T }

func (t workflowConformanceT) Run(name string, f func(workflowstate.ConformanceT)) bool {
	return t.T.Run(name, func(child *testing.T) { f(workflowConformanceT{child}) })
}

func TestWeftLocalWorkflowStateConformance(t *testing.T) {
	t.Setenv("WEFT_PLUGIN_CONFIG", "")
	got := workflowstate.RunConformance(workflowConformanceT{t}, localWorkflowAdapter{})
	for _, diff := range workflowstate.DiffVerdicts(got, workflowstate.ExpectedVerdicts()) {
		t.Error(diff)
	}
	for _, id := range workflowstate.CaseIDs() {
		if _, ok := got[id]; !ok {
			t.Errorf("case %s was not executed", id)
		}
	}
}

// Keep core validation outside the stdlib-only contract module. TaskStatuses is
// generated from the canonical lifecycle and is also used by production validation.
func TestWorkflowStateFixtureDefinitionsValidate(t *testing.T) {
	t.Parallel()
	for _, c := range workflowstate.Cases() {
		t.Run(c.ID, func(t *testing.T) {
			ref := c.Scenario.Definition
			var body []byte
			if ref.Canonical != "" {
				var err error
				body, err = sdlccontract.Read(ref.Canonical)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				body = []byte(workflowDefinitionYAML(t, ref))
			}
			def, err := process.ParseAndValidate(body, c.ID)
			if err != nil {
				t.Fatalf("fixture definition: %v", err)
			}
			if err := process.ValidateStatusProjections(def, model.TaskStatuses()); err != nil {
				t.Fatalf("fixture status projections: %v", err)
			}
		})
	}
}

func TestWorkflowDefinitionIgnoresStorageProjection(t *testing.T) {
	t.Parallel()
	d := &workflowstate.Definition{Name: "literal-storage", Initial: "entry", States: []workflowstate.State{
		{Name: "entry", Claimable: true, ClaimTarget: "work"},
		{Name: "work", ExecutorAction: "implement"},
		{Name: "done", Terminal: true, TerminalKind: "success"},
	}, Transitions: []workflowstate.Transition{{From: "entry", To: []string{"work"}}, {From: "work", To: []string{"done"}}}}
	ref := workflowstate.DefinitionRef{Inline: d}
	before := workflowDefinitionYAML(t, ref)
	for i := range d.States {
		d.States[i].StorageProjection = "blocked"
	}
	if after := workflowDefinitionYAML(t, ref); after != before {
		t.Fatal("literal provider routed storage-only metadata into its process definition")
	}
}
