package executor

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/process"
)

const namedPlacementFixture = "fixture-provider"

const placementWorkflow = `process: {name: opaque}
initial: first
states:
 - {name: first, executor_action: work, execution: {engine: alternate, model: "model:suffix", options: {effort: high}, execution_timeout: 2m, context_transfer: none}}
 - {name: later, executor_action: work}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [later]}
 - {from: later, to: [done]}
`

func namedExecutionProfile() PlacementExecutionProfile {
	return NewPlacementExecutionProfile(PlacementExecutionCapabilities{
		Name: namedPlacementFixture, ExecutionSettingsVersion: 1, RunStateVersion: 1,
		ManagedWorkspace: true, CompletionPolicy: CompletionProviderReported,
		WorkerBindingVersion: 2, DelegatedGatesVersion: 1,
	})
}

func placementDefinition(t *testing.T, input string) *process.ProcessDefinition {
	t.Helper()
	def, err := process.ParseProcessYAML([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func expectPlacementRefusal(t *testing.T, err error, reason, state, field string) {
	t.Helper()
	var refusal *ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != reason || refusal.Placement != namedPlacementFixture ||
		refusal.State != state || refusal.Field != field {
		t.Fatalf("want placement refusal %s for state %q field %q, got %v", reason, state, field, err)
	}
}

func TestNamedPlacementStagedAdmission(t *testing.T) {
	profile := namedExecutionProfile()
	contract := TaskContract{ExecutionSettingsVersion: 1}
	def := placementDefinition(t, placementWorkflow)
	lease := TaskLease{
		Run: RunBinding{Placement: namedPlacementFixture}, Contract: contract,
		Workflow: &WorkflowSpec{ProcessYAML: placementWorkflow, StartState: "first", TargetState: "done"},
	}

	if mode, err := ExecutionModeWithProfile(profile, def, contract, ExecutionPlacementBounds{TargetState: "done"}); err != nil || mode != ExecutionStaged {
		t.Errorf("injected placement should admit supported staged settings, got %q, %v", mode, err)
	}
	if mode, err := ExecutionSettingsModeWithProfile(profile, def, contract); err != nil || mode != ExecutionStaged {
		t.Errorf("settings admission got %q, %v", mode, err)
	}
	if mode, err := CheckLeaseExecutionWithProfile(profile, lease); err != nil || mode != ExecutionStaged {
		t.Errorf("lease admission got %q, %v", mode, err)
	}
	for _, check := range []func() error{
		func() error { return CheckStagePlacementWithProfile(profile, def.States["first"]) },
		func() error { return CheckStageExecutionWithProfile(ExecutionStaged, profile, def.States["first"]) },
		func() error { return CheckArtifactStagePlacementWithProfile(profile, def.States["first"]) },
	} {
		if err := check(); err != nil {
			t.Errorf("stage backstop refused supported settings: %v", err)
		}
	}
}

func TestStringPlacementRefusesUnattachedNamedPlacement(t *testing.T) {
	def := placementDefinition(t, placementWorkflow)
	_, err := ExecutionModeForPlacement(namedPlacementFixture, def, TaskContract{ExecutionSettingsVersion: 1})
	expectPlacementRefusal(t, err, ExecutionPlacementUnsupported, "first", "execution")

	for name, check := range map[string]func() error{
		"mode": func() error {
			_, err := ExecutionModeForPlacement(namedPlacementFixture, nil, TaskContract{})
			return err
		},
		"settings": func() error {
			_, err := ExecutionSettingsModeForPlacement(namedPlacementFixture, nil, TaskContract{})
			return err
		},
		"lease": func() error {
			_, err := CheckLeaseExecution(TaskLease{Run: RunBinding{Placement: namedPlacementFixture}})
			return err
		},
	} {
		t.Run("flat/"+name, func(t *testing.T) {
			expectPlacementRefusal(t, check(), ExecutionPlacementUnsupported, "", "")
		})
	}
}

func TestNamedPlacementRequiresWorkflowVersions(t *testing.T) {
	def := placementDefinition(t, placementWorkflow)
	first := def.States["first"]
	first.Execution = nil
	def.States["first"] = first
	for _, tc := range []struct {
		name, capability string
		profile          PlacementExecutionProfile
		version          int
	}{
		{"unstamped", "execution_settings_v1", namedExecutionProfile(), 0},
		{"unknown settings version", "execution_settings_v1", namedExecutionProfile(), 2},
		{"no negotiated run state", "run_state_v1", NewPlacementExecutionProfile(PlacementExecutionCapabilities{
			Name: namedPlacementFixture, ExecutionSettingsVersion: 1,
		}), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ExecutionModeWithProfile(tc.profile, def, TaskContract{ExecutionSettingsVersion: tc.version}, ExecutionPlacementBounds{})
			var refusal *ExecutionPlacementError
			if !errors.As(err, &refusal) || refusal.Reason != ExecutionContractUnsupported || refusal.Capability != tc.capability {
				t.Fatalf("want %s refusal, got %v", tc.capability, err)
			}
		})
	}
	if mode, err := ExecutionModeWithProfile(namedExecutionProfile(), def, TaskContract{ExecutionSettingsVersion: 1}, ExecutionPlacementBounds{}); mode != ExecutionStaged || err != nil {
		t.Fatalf("named workflow without declarations must run in staged mode, got %q, %v", mode, err)
	}
}

func TestNamedPlacementFlatLeaseRequiresMatchingProfile(t *testing.T) {
	lease := TaskLease{Run: RunBinding{Placement: namedPlacementFixture}}
	if mode, err := CheckLeaseExecutionWithProfile(namedExecutionProfile(), lease); mode != ExecutionLegacy || err != nil {
		t.Fatalf("matching profile refused permitted flat lease: %q, %v", mode, err)
	}
	for _, profile := range []PlacementExecutionProfile{
		{},
		NewPlacementExecutionProfile(PlacementExecutionCapabilities{Name: "another-provider"}),
	} {
		_, err := CheckLeaseExecutionWithProfile(profile, lease)
		expectPlacementRefusal(t, err, ExecutionPlacementUnsupported, "", "")
	}
}

func TestNamedPlacementRefusesUnsupportedStageSettings(t *testing.T) {
	profile := namedExecutionProfile()
	contract := TaskContract{ExecutionSettingsVersion: 1}
	for _, tc := range []struct {
		field, reason string
		state         process.State
	}{
		{"execution.session_affinity", ExecutionFeatureUnsupported, process.State{Execution: &process.ExecutionSettings{SessionAffinity: "first"}}},
		{"execution.independent_of", ExecutionFeatureUnsupported, process.State{Execution: &process.ExecutionSettings{IndependentOf: "author"}}},
		{"execution.context_transfer", ExecutionFeatureUnsupported, process.State{Execution: &process.ExecutionSettings{ContextTransfer: "run_log"}}},
		{"execution.fallback_models", ExecutionFeatureUnsupported, process.State{Execution: &process.ExecutionSettings{FallbackModelsSet: true}}},
		{"execution.capacity_fallback", ExecutionFeatureUnsupported, process.State{Execution: &process.ExecutionSettings{CapacityFallback: &process.CapacityFallback{}}}},
		{"outputs", "ARTIFACT_PLACEMENT_UNSUPPORTED", process.State{Outputs: []process.OutputArtifact{{Name: "result"}}}},
		{"artifact_hook", "ARTIFACT_PLACEMENT_UNSUPPORTED", process.State{ArtifactHook: &process.ArtifactHook{Version: 1, Handler: "opaque"}}},
	} {
		t.Run(tc.field, func(t *testing.T) {
			state := tc.state
			state.Name, state.ExecutorAction = "first", "work"
			def := placementDefinition(t, placementWorkflow)
			def.States[state.Name] = state
			_, err := ExecutionModeWithProfile(profile, def, contract, ExecutionPlacementBounds{})
			expectPlacementRefusal(t, err, tc.reason, state.Name, tc.field)
			_, err = ExecutionSettingsModeWithProfile(profile, def, contract)
			expectPlacementRefusal(t, err, tc.reason, state.Name, tc.field)
			expectPlacementRefusal(t, CheckStageExecutionWithProfile(ExecutionStaged, profile, state), tc.reason, state.Name, tc.field)
		})
	}
}

func TestNamedPlacementRefusesRestrictedBounds(t *testing.T) {
	def := placementDefinition(t, placementWorkflow)
	for _, tc := range []struct {
		field, state string
		bounds       ExecutionPlacementBounds
	}{
		{"stage_range", "first", ExecutionPlacementBounds{StartState: "first", TargetState: "done", StageRange: true}},
		{"range_handoff", "later", ExecutionPlacementBounds{StartState: "later", TargetState: "done", RangeHandoff: true}},
		{"target_state", "later", ExecutionPlacementBounds{StartState: "first", TargetState: "later"}},
	} {
		t.Run(tc.field, func(t *testing.T) {
			_, err := ExecutionModeWithProfile(namedExecutionProfile(), def, TaskContract{ExecutionSettingsVersion: 1}, tc.bounds)
			expectPlacementRefusal(t, err, ExecutionFeatureUnsupported, tc.state, tc.field)
		})
	}
}

func TestNamedPlacementLaterEntryStillChecksEntireDefinition(t *testing.T) {
	const workflow = `process: {name: opaque}
initial: first
states:
 - {name: first, executor_action: work, execution: {session_affinity: first}}
 - {name: later, executor_action: work}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [later]}
 - {from: later, to: [done]}
`
	lease := TaskLease{
		Run: RunBinding{Placement: namedPlacementFixture}, Contract: TaskContract{ExecutionSettingsVersion: 1},
		Workflow: &WorkflowSpec{ProcessYAML: workflow, StartState: "later", TargetState: "done"},
	}
	_, err := CheckLeaseExecutionWithProfile(namedExecutionProfile(), lease)
	expectPlacementRefusal(t, err, ExecutionFeatureUnsupported, "first", "execution.session_affinity")
}

func TestNamedPlacementRefusesShippedDefaultWorkflow(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "sdlc-contract", "workflows", "software-engineering.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	lease := TaskLease{
		Run: RunBinding{Placement: namedPlacementFixture}, Contract: TaskContract{ExecutionSettingsVersion: 1},
		Workflow: &WorkflowSpec{ProcessYAML: string(data)},
	}
	_, err = CheckLeaseExecutionWithProfile(namedExecutionProfile(), lease)
	// The first unsupported state in name order declares both features. Outputs take precedence.
	expectPlacementRefusal(t, err, "ARTIFACT_PLACEMENT_UNSUPPORTED", "design_ready", "outputs")
}

func TestNamedPlacementModelLessPiUsesNoNativeSession(t *testing.T) {
	profile := namedExecutionProfile()
	def := placementDefinition(t, placementWorkflow)
	base := TaskLease{
		RequiredEngine: "alternate",
		Contract:       TaskContract{ExecutorDefaults: ExecutionSettingsSnapshot{"alternate": {Adapter: "pi"}}},
	}
	if NativeSessionAdapterWithProfile(profile, "pi") {
		t.Error("non-session profile would open a native pi session")
	}
	if err := CheckStageModelsWithProfile(profile, def, "later", "done", base); err != nil {
		t.Errorf("non-session pi should not require a session model: %v", err)
	}
	var refusal *StageModelRequiredError
	if err := CheckStageModels(def, "later", "done", base); !errors.As(err, &refusal) || refusal.Adapter != "pi" {
		t.Errorf("built-in model requirement changed: %v", err)
	}
}
