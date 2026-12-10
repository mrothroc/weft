package executor

import (
	"errors"
	"testing"
	"wefthq.dev/weft/core/process"
)

func TestPoolStageSettingsAdmissionCorridor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: entry
states:
 - {name: entry, executor_action: work}
 - {name: inspect, executor_action: inspect, execution: {}}
 - {name: bypass, executor_action: work}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: entry, to: [inspect, bypass]}
 - {from: inspect, to: [done]}
 - {from: bypass, to: [done]}
`
	def, err := process.ParseProcessYAML([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	// A pool request recorded without a settings contract stays legacy while
	// the declared stage is avoidable or beyond the arrival boundary, and is
	// refused when the stage is its start or unavoidable.
	mode, err := ExecutionModeForPlacement("pool", def, TaskContract{}, "entry", "done")
	if err != nil || mode != ExecutionLegacy {
		t.Fatalf("ambiguous unversioned start refused: mode=%s err=%v", mode, err)
	}
	_, err = ExecutionModeForPlacement("pool", def, TaskContract{}, "inspect", "done")
	var refusal *ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != ExecutionContractUnsupported || refusal.State != "inspect" {
		t.Fatalf("unversioned review start admitted: %v", err)
	}
	// The supported contract executes every start and corridor.
	for _, cursor := range [][2]string{{"entry", "done"}, {"inspect", "done"}, {"entry", "inspect"}} {
		if mode, err := ExecutionModeForPlacement("pool", def, TaskContract{ExecutionSettingsVersion: 1}, cursor[0], cursor[1]); err != nil || mode != ExecutionStaged {
			t.Fatalf("supported corridor %v refused: mode=%s err=%v", cursor, mode, err)
		}
	}
	def.Transitions["entry"] = []string{"inspect"}
	_, err = ExecutionModeForPlacement("pool", def, TaskContract{}, "entry", "done")
	if !errors.As(err, &refusal) || refusal.State != "inspect" {
		t.Fatalf("unavoidable unversioned review admitted: %v", err)
	}
	mode, err = ExecutionModeForPlacement("pool", def, TaskContract{}, "entry", "inspect")
	if err != nil || mode != ExecutionLegacy {
		t.Fatalf("arrival boundary refused: %s %v", mode, err)
	}
}
