package worker

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestRunObservationGateRosterSource(t *testing.T) {
	for _, tc := range []struct {
		name, source       string
		workflow, evaluate bool
	}{
		{"flat empty", "contract", false, false},
		{"workflow unobserved", "unobserved", true, false},
		{"workflow evaluated", "evaluations", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			binding := executor.LeaseBinding{Run: fixtureRun("token", "generation"), ExecutionID: "executor", TaskID: "task", Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
			session, err := executor.NewRunEventSession(binding, reviewRecordingSink{}, 1)
			if err != nil {
				t.Fatal(err)
			}
			if tc.evaluate {
				if _, err = session.Deliver(t.Context(), executor.RunEvent{Kind: "gate_evaluation", Payload: []byte(`{"gate_name":"lint"}`)}); err != nil {
					t.Fatal(err)
				}
			}
			lease := &executor.TaskLease{Run: binding.Run}
			if tc.workflow {
				lease.Workflow = &executor.WorkflowSpec{}
			}
			observation := buildRunObservation(lease, &runExecutionDeps{session: session}, nil)
			raw, err := json.Marshal(observation)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err = json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["GateRosterSource"] != tc.source {
				t.Fatalf("gate provenance=%v, want %s: %s", fields["GateRosterSource"], tc.source, raw)
			}
			if tc.evaluate && (len(observation.GateNames) != 1 || observation.GateNames[0] != "lint") {
				t.Fatal("lost observed gate", observation.GateNames)
			}
		})
	}
}
