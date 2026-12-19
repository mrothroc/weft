package executor

import (
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/process"
)

func TestEffectiveDefinitionRejectsNilWorkflow(t *testing.T) {
	var workflow *WorkflowSpec
	if def, err := workflow.EffectiveDefinition(); err == nil || def != nil {
		t.Fatalf("nil workflow returned definition %v and error %v", def, err)
	}
}

func TestExecutionContractCopies(t *testing.T) {
	const input = `{"execution_settings_version":1,"executor_options":{"model_reasoning_effort":"high"},"executor_defaults":{"native":{"adapter":"codex","model":"fixture","options":{"model_reasoning_effort":"medium"}}}}`
	var contract TaskContract
	if err := json.Unmarshal([]byte(input), &contract); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(contract)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"execution_settings_version", "executor_options", "executor_defaults"} {
		if _, ok := got[key]; !ok {
			t.Errorf("contract dropped %s", key)
		}
	}
}

func TestExecutionPlacementMode(t *testing.T) {
	for _, block := range []string{"{}", "{engine: native}", "{options: {effort: high}}", "{session_affinity: alpha}", "{context_transfer: none}"} {
		def, err := process.ParseProcessYAML([]byte("process: {name: opaque}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: " + block + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		// Both placements run a supported declaration; neither runs it without
		// the v1 contract, and a placement with no staged runner is refused.
		for _, placement := range []string{"pool", "adhoc"} {
			if mode, err := ExecutionModeForPlacement(placement, def, TaskContract{ExecutionSettingsVersion: 1}); err != nil || mode != ExecutionStaged {
				t.Fatalf("%s rejected supported declaration: %s %v", placement, mode, err)
			}
			_, err = ExecutionModeForPlacement(placement, def, TaskContract{})
			var refusal *ExecutionPlacementError
			if !errors.As(err, &refusal) || refusal.Reason != ExecutionContractUnsupported || refusal.Placement != placement {
				t.Fatalf("%s ran a declaration without its contract: %v", placement, err)
			}
		}
		_, err = ExecutionModeForPlacement("", def, TaskContract{ExecutionSettingsVersion: 1})
		var refusal *ExecutionPlacementError
		if !errors.As(err, &refusal) || refusal.Reason != ExecutionPlacementUnsupported {
			t.Fatalf("unknown placement admitted: %v", err)
		}
	}
	if mode, err := ExecutionModeForPlacement("pool", nil, TaskContract{Model: "baseline"}); err != nil || mode != ExecutionLegacy {
		t.Fatalf("legacy changed: %s %v", mode, err)
	}
	for _, block := range []string{"{context_transfer: run_log}", "{fallback_models: []}", "{fallback_models: [{model: secondary, options: {effort: low}}]}", "{capacity_fallback: {}}"} {
		def, err := process.ParseProcessYAML([]byte("process: {name: opaque}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: " + block + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		for _, placement := range []string{"pool", "adhoc"} {
			_, err = ExecutionModeForPlacement(placement, def, TaskContract{ExecutionSettingsVersion: 1})
			var refusal *ExecutionPlacementError
			if !errors.As(err, &refusal) || refusal.Reason != ExecutionFeatureUnsupported {
				t.Fatalf("%s: future configuration was not refused: %v", placement, err)
			}
		}
	}
}

func TestExecutionContractIsolation(t *testing.T) {
	original := TaskContract{ExecutorOptions: map[string]string{"effort": "high"}, ExecutorDefaults: ExecutionSettingsSnapshot{"native": {Adapter: "codex", Options: map[string]string{"effort": "medium"}}}}
	copied := original.CloneExecutionSettings()
	copied.ExecutorOptions["effort"] = "low"
	copied.ExecutorDefaults["native"].Options["effort"] = "low"
	if original.ExecutorOptions["effort"] != "high" || original.ExecutorDefaults["native"].Options["effort"] != "medium" {
		t.Fatal("copied contract mutated original")
	}
}

func TestLegacyMalformedWorkflowKeepsRunnerAdmission(t *testing.T) {
	lease := TaskLease{Run: RunBinding{Placement: "pool"}, Workflow: &WorkflowSpec{ProcessYAML: "invalid"}}
	mode, err := CheckLeaseExecution(lease)
	if err != nil || mode != ExecutionLegacy {
		t.Fatalf("preflight changed legacy parse-failure ownership: %s %v", mode, err)
	}
	lease.Workflow.ProcessYAML = "process: {name: opaque}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: null\n"
	if _, err := CheckLeaseExecution(lease); err == nil {
		t.Fatal("explicit malformed execution escaped preflight")
	}
}
