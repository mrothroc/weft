package executor

import (
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/process"
)

func TestArtifactHookRequirementSharedWithPlacement(t *testing.T) {
	for _, tc := range []struct {
		name, reason      string
		outputs, settings bool
	}{
		{"ordinary", "", false, false},
		{"settings", ExecutionPlacementUnsupported, false, true},
		{"outputs", "ARTIFACT_PLACEMENT_UNSUPPORTED", true, false},
		{"both", "ARTIFACT_PLACEMENT_UNSUPPORTED", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			state := process.State{Name: "opaque"}
			if tc.outputs {
				state.Outputs = []process.OutputArtifact{{Name: "report", Path: ".weft/artifacts/report.md"}}
			}
			if tc.settings {
				state.Execution = &process.ExecutionSettings{}
			}
			if got := ArtifactHookRequired(state); got != tc.outputs {
				t.Fatalf("hook requirement=%v want %v", got, tc.outputs)
			}
			// Both placements execute declared stages; a placement with no
			// staged runner keeps the artifact-first classification, and a
			// legacy-mode run refuses any declared stage it reaches.
			if err := CheckStagePlacement("pool", state); err != nil {
				t.Fatal(err)
			}
			err := CheckStagePlacement("", state)
			legacy := CheckStageExecution(ExecutionLegacy, "pool", state)
			if err := CheckStageExecution(ExecutionStaged, "pool", state); err != nil {
				t.Fatal(err)
			}
			if tc.reason == "" {
				if err != nil || legacy != nil {
					t.Fatal(err, legacy)
				}
			} else {
				var placement *ExecutionPlacementError
				if !errors.As(err, &placement) || placement.Reason != tc.reason {
					t.Fatalf("classification disagrees: %v", err)
				}
				if !errors.As(legacy, &placement) || placement.Reason != ExecutionContractUnsupported || placement.State != "opaque" {
					t.Fatalf("legacy stage entry admitted a declared stage: %v", legacy)
				}
			}
			if err := CheckStagePlacement("adhoc", state); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRequiredAdmissionStages(t *testing.T) {
	for _, tc := range []struct {
		name, start, end   string
		ambiguous, invalid bool
		want               []string
	}{
		{name: "defaults", want: []string{"entry", "artifact"}},
		{name: "mapped start", start: "artifact", want: []string{"artifact"}},
		{name: "arrival boundary", end: "artifact", want: []string{"entry"}},
		{name: "same endpoint", start: "artifact", end: "artifact", want: []string{"artifact"}},
		{name: "ambiguous", ambiguous: true, want: []string{"entry"}},
		{name: "invalid initial", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			def := &process.ProcessDefinition{Initial: "entry", States: map[string]process.State{
				"entry": {}, "artifact": {}, "bypass": {}, "unreachable": {}, "done": {Name: "done", Terminal: true},
			}, Transitions: map[string][]string{"entry": {"artifact"}, "artifact": {"entry", "done"}, "bypass": {"done"}}}
			if tc.ambiguous {
				def.Transitions["entry"] = []string{"artifact", "bypass"}
			}
			if tc.invalid {
				def.Initial = "absent"
			}
			stages, err := RequiredAdmissionStages(def, tc.start, tc.end)
			if tc.invalid {
				var graph *process.ForwardCorridorError
				if !errors.As(err, &graph) || graph.Reason != process.ForwardCorridorInvalidDefinition {
					t.Fatalf("invalid definition accepted: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, stage := range stages {
				names = append(names, stage.Name)
			}
			if !reflect.DeepEqual(names, tc.want) {
				t.Fatalf("stages=%v want %v", names, tc.want)
			}
			if def.States["entry"].Name != "" {
				t.Fatal("selector mutated definition")
			}
		})
	}
}
