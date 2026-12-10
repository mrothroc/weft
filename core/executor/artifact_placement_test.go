package executor

import (
	"errors"
	"testing"
	"wefthq.dev/weft/core/process"
)

func TestArtifactPlacementAdmission(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := "process: {name: opaque}\ninitial: alpha\nstates:\n - name: alpha\n   executor_action: compose\n   outputs: [{name: result, path: .weft/artifacts/result.md}]\n   artifact_hook: {version: 1, handler: opaque}\n"
	def, err := process.ParseProcessYAML([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if mode, err := ExecutionModeForPlacement("pool", def, TaskContract{ExecutionSettingsVersion: 1}); err != nil || mode != ExecutionStaged {
		t.Fatalf("supported pool artifact admission refused: %s %v", mode, err)
	}
	_, err = ExecutionModeForPlacement("pool", def, TaskContract{})
	var refusal *ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != ExecutionContractUnsupported || refusal.State != "alpha" {
		t.Fatalf("pool artifact start admitted without a contract: %v", err)
	}
	// A replayed lease is checked again: no contract, or no staged runner.
	for _, placement := range []string{"pool", ""} {
		if _, err := CheckLeaseExecution(TaskLease{Run: RunBinding{Placement: placement}, Workflow: &WorkflowSpec{ProcessYAML: raw}}); err == nil {
			t.Fatalf("replay admitted artifacts for %q", placement)
		}
	}
	_, err = CheckLeaseExecution(TaskLease{Run: RunBinding{Placement: ""}, Workflow: &WorkflowSpec{ProcessYAML: raw}, Contract: TaskContract{ExecutionSettingsVersion: 1}})
	if !errors.As(err, &refusal) || refusal.Reason != "ARTIFACT_PLACEMENT_UNSUPPORTED" {
		t.Fatalf("unknown placement admitted artifacts: %v", err)
	}
}

func TestArtifactPlacementForwardCorridor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: queued
states:
 - {name: queued}
 - name: compose
   executor_action: compose
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: implement, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: queued, to: [compose, implement]}
 - {from: compose, to: [implement]}
 - {from: implement, to: [done, queued]}
`
	for _, tc := range []struct {
		start  string
		refuse bool
	}{{"compose", true}, {"queued", false}, {"implement", false}} {
		t.Run(tc.start, func(t *testing.T) {
			mode, err := CheckLeaseExecution(TaskLease{Run: RunBinding{Placement: "pool"}, Workflow: &WorkflowSpec{ProcessYAML: raw, StartState: tc.start}})
			if tc.refuse {
				var refusal *ExecutionPlacementError
				if !errors.As(err, &refusal) || refusal.Reason != ExecutionContractUnsupported || refusal.State != "compose" {
					t.Fatalf("admission: %v", err)
				}
			} else if err != nil || mode != ExecutionLegacy {
				t.Fatalf("forward-only unversioned pool work refused: mode=%s error=%v", mode, err)
			}
			mode, err = CheckLeaseExecution(TaskLease{Run: RunBinding{Placement: "pool"}, Workflow: &WorkflowSpec{ProcessYAML: raw, StartState: tc.start}, Contract: TaskContract{ExecutionSettingsVersion: 1}})
			if err != nil || mode != ExecutionStaged {
				t.Fatalf("supported pool corridor refused: mode=%s error=%v", mode, err)
			}
		})
	}
}

func TestArtifactPlacementUnavoidableCorridor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: queued
states:
 - {name: queued}
 - name: compose
   executor_action: compose
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: queued, to: [compose]}
 - {from: compose, to: [done]}
`
	_, err := CheckLeaseExecution(TaskLease{Run: RunBinding{Placement: "pool"}, Workflow: &WorkflowSpec{ProcessYAML: raw, StartState: "queued", TargetState: "done"}})
	var refusal *ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != ExecutionContractUnsupported || refusal.State != "compose" {
		t.Fatalf("unavoidable artifact was admitted without a contract: %v", err)
	}
	if mode, err := CheckLeaseExecution(TaskLease{Run: RunBinding{Placement: "pool"}, Workflow: &WorkflowSpec{ProcessYAML: raw, StartState: "queued", TargetState: "done"}, Contract: TaskContract{ExecutionSettingsVersion: 1}}); err != nil || mode != ExecutionStaged {
		t.Fatalf("supported unavoidable artifact refused: %s %v", mode, err)
	}
	// The end is an arrival boundary: outputs after it do not constrain this run.
	mode, err := CheckLeaseExecution(TaskLease{Run: RunBinding{Placement: "pool"}, Workflow: &WorkflowSpec{ProcessYAML: raw, StartState: "queued", TargetState: "queued"}})
	if err != nil || mode != ExecutionLegacy {
		t.Fatalf("artifact beyond end refused: mode=%s error=%v", mode, err)
	}
}
