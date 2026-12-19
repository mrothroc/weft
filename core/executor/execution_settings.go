package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/process"
)

const ExecutionSettingsVersion = 1

// StageOverridesVersion requires a frozen patch alongside the original YAML.
const StageOverridesVersion = 2

// UnmarshalJSON retains the presence of stage_overrides (including null)
// while preserving the existing open workflow envelope.
func (w *WorkflowSpec) UnmarshalJSON(raw []byte) error {
	type wire WorkflowSpec
	var value wire
	fields, err := jsonstrict.Object(raw, []string{"stage_overrides"}, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if fields["stage_overrides"] != nil {
		if err := value.StageOverrides.DecodeJSON(fields["stage_overrides"]); err != nil {
			return err
		}
	}
	*w = WorkflowSpec(value)
	return nil
}

func (w *WorkflowSpec) EffectiveDefinition() (*process.ProcessDefinition, error) {
	if w == nil {
		return nil, errors.New("missing workflow specification")
	}
	base, err := process.ParseProcessYAML([]byte(w.ProcessYAML))
	if err != nil {
		return nil, err
	}
	return w.StageOverrides.Apply(base)
}

func (w *WorkflowSpec) HasStageOverrides() bool { return w != nil && w.StageOverrides != nil }

func (c TaskContract) StagedVersion() bool {
	return c.ExecutionSettingsVersion == ExecutionSettingsVersion || c.ExecutionSettingsVersion == StageOverridesVersion
}

const ExecutionPlacementUnsupported = "EXECUTION_PLACEMENT_UNSUPPORTED"
const ExecutionFeatureUnsupported = "EXECUTION_FEATURE_UNSUPPORTED"
const ExecutionContractUnsupported = "EXECUTION_CONTRACT_UNSUPPORTED"

type ExecutorDefaults struct {
	ExecutionTimeout *time.Duration    `json:"execution_timeout,omitempty"`
	Adapter          string            `json:"adapter"`
	Model            string            `json:"model,omitempty"`
	Options          map[string]string `json:"options,omitempty"`
	Sandbox          string            `json:"sandbox,omitempty"`
	WorkDir          string            `json:"work_dir,omitempty"`
}

type ExecutionSettingsSnapshot map[string]ExecutorDefaults

func (s ExecutionSettingsSnapshot) Clone() ExecutionSettingsSnapshot {
	if s == nil {
		return nil
	}
	result := make(ExecutionSettingsSnapshot, len(s))
	for name, settings := range s {
		settings.Options = maps.Clone(settings.Options)
		if settings.ExecutionTimeout != nil {
			value := *settings.ExecutionTimeout
			settings.ExecutionTimeout = &value
		}
		result[name] = settings
	}
	return result
}

func (s ExecutionSettingsSnapshot) HasOptions(engine string) bool {
	if engine != "" {
		return len(s[engine].Options) > 0
	}
	for _, settings := range s {
		if len(settings.Options) > 0 {
			return true
		}
	}
	return false
}

type ExecutionMode string

const ExecutionLegacy ExecutionMode = "legacy"

// ExecutionStaged is the run-state-backed staged runner, for either placement.
// The value predates pool support and is kept for existing embedders.
const ExecutionStaged ExecutionMode = "adhoc_execution"

// ExecutionAdhoc is the original name of ExecutionStaged.
const ExecutionAdhoc = ExecutionStaged

// ExecutionPlacementError is a pre-execution refusal, never a terminal report.
type ExecutionPlacementError struct {
	Reason     string
	Placement  string
	Capability string
	State      string
	Field      string
}

func (e *ExecutionPlacementError) Error() string {
	return fmt.Sprintf("%s: placement=%s capability=%s state=%s field=%s", e.Reason, e.Placement, e.Capability, e.State, e.Field)
}
func (e *ExecutionPlacementError) ReasonCode() string { return e.Reason }

// ExecutionPlacementBounds carries the mapped workflow cursor and any explicit
// range request. A mapped start alone does not request a stage range.
type ExecutionPlacementBounds struct {
	StartState   string
	TargetState  string
	StageRange   bool
	RangeHandoff bool
}

// ExecutionModeForPlacement keeps the built-in legacy path separate from
// explicit settings. The optional cursor supplies the mapped start and target.
func ExecutionModeForPlacement(placement string, def *process.ProcessDefinition, contract TaskContract, cursor ...string) (ExecutionMode, error) {
	var bounds ExecutionPlacementBounds
	if len(cursor) > 0 {
		bounds.StartState = cursor[0]
	}
	if len(cursor) > 1 {
		bounds.TargetState = cursor[1]
	}
	return ExecutionModeWithProfile(compatibilityPlacementProfile(placement), def, contract, bounds)
}

// ExecutionSettingsModeForPlacement checks settings before the cursor is known.
// Pool stage declarations require cursor-aware admission.
func ExecutionSettingsModeForPlacement(placement string, def *process.ProcessDefinition, contract TaskContract) (ExecutionMode, error) {
	return ExecutionSettingsModeWithProfile(compatibilityPlacementProfile(placement), def, contract)
}

// ExecutionModeWithProfile admits a flat contract or a resolved workflow.
// Named workflows require a staged contract and whole-definition admission.
func ExecutionModeWithProfile(profile PlacementExecutionProfile, def *process.ProcessDefinition, contract TaskContract, bounds ExecutionPlacementBounds) (ExecutionMode, error) {
	return executionModeForProfile(profile, def, contract, true, bounds)
}

// ExecutionSettingsModeWithProfile checks settings before the cursor is known.
// A resolved definition still receives whole-definition admission for a named profile.
func ExecutionSettingsModeWithProfile(profile PlacementExecutionProfile, def *process.ProcessDefinition, contract TaskContract) (ExecutionMode, error) {
	if profile.policy == placementProfilePool || profile.policy == placementProfileUnattached {
		def = nil
	}
	return executionModeForProfile(profile, def, contract, false, ExecutionPlacementBounds{})
}

func executionModeForProfile(profile PlacementExecutionProfile, def *process.ProcessDefinition, contract TaskContract, artifacts bool, bounds ExecutionPlacementBounds) (ExecutionMode, error) {
	if profile.policy == placementProfileMissing {
		return "", profile.refusal(ExecutionPlacementUnsupported, "", "", "")
	}
	if err := checkPlacementBounds(profile, def, bounds); err != nil {
		return "", err
	}
	// Pool preserves the unavoidable-stage check for legacy contracts.
	// Unattached legacy callers retain the existing stage-specific diagnostics.
	if artifacts && def != nil && (profile.policy == placementProfilePool || profile.policy == placementProfileUnattached) {
		stages, err := RequiredAdmissionStages(def, bounds.StartState, bounds.TargetState)
		if err != nil {
			return "", err
		}
		for _, state := range stages {
			if _, capability, _ := stageRequirement(state); capability == "" {
				continue
			}
			if profile.policy == placementProfilePool && !contract.HasExecutionSettings() {
				err = CheckStageExecutionWithProfile(ExecutionLegacy, profile, state)
			} else {
				err = CheckStagePlacementWithProfile(profile, state)
			}
			if err != nil {
				return "", err
			}
		}
	}
	if profile.policy == placementProfilePool && !contract.HasExecutionSettings() {
		return ExecutionLegacy, nil
	}

	var names []string
	if def != nil {
		names = slices.Sorted(maps.Keys(def.States))
	}
	if profile.policy == placementProfileNamed && def != nil {
		if err := checkNamedWorkflowVersions(profile, contract.ExecutionSettingsVersion); err != nil {
			return "", err
		}
		for _, name := range names {
			state := def.States[name]
			state.Name = name
			if err := checkNamedStageFeatures(profile, state); err != nil {
				return "", err
			}
		}
		return ExecutionStaged, nil
	}
	capability := executionSettingsCapability(def, names, contract, artifacts)
	if profile.policy == placementProfileUnattached {
		if capability == "" && profile.capabilities.Name == "" {
			return ExecutionLegacy, nil
		}
		return "", profile.refusal(ExecutionPlacementUnsupported, capability, "", "")
	}
	if capability == "" {
		return ExecutionLegacy, nil
	}
	for _, name := range names {
		if err := checkStageExecutionFeatures(profile, name, def.States[name].Execution); err != nil {
			return "", err
		}
	}
	if !contract.StagedVersion() || profile.capabilities.ExecutionSettingsVersion != ExecutionSettingsVersion {
		return "", profile.refusal(ExecutionContractUnsupported, "execution_settings_v1", "", "")
	}
	return ExecutionStaged, nil
}

// executionSettingsCapability preserves the compatibility diagnostic and the
// decision to enter staged mode when legacy callers declare settings.
func executionSettingsCapability(def *process.ProcessDefinition, names []string, contract TaskContract, artifacts bool) string {
	var capability string
	for _, name := range names {
		state := def.States[name]
		if artifacts && len(state.Outputs) > 0 {
			capability = "artifact_hooks_v1"
		}
		if state.Execution == nil {
			continue
		}
		if state.Execution.SessionAffinity != "" || state.Execution.IndependentOf != "" {
			return "run_state"
		}
		if capability == "" {
			capability = "stage_execution_settings"
		}
	}
	if capability == "" && contract.HasExecutionSettings() {
		return "executor_options"
	}
	return capability
}

func checkNamedWorkflowVersions(profile PlacementExecutionProfile, contractVersion int) error {
	if contractVersion != ExecutionSettingsVersion || profile.capabilities.ExecutionSettingsVersion != ExecutionSettingsVersion {
		return profile.refusal(ExecutionContractUnsupported, "execution_settings_v1", "", "")
	}
	if profile.capabilities.RunStateVersion != 1 {
		return profile.refusal(ExecutionContractUnsupported, "run_state_v1", "", "")
	}
	return nil
}

func checkPlacementBounds(profile PlacementExecutionProfile, def *process.ProcessDefinition, bounds ExecutionPlacementBounds) error {
	if profile.capabilities.StageRange {
		return nil
	}
	start := bounds.StartState
	if start == "" && def != nil {
		start = def.Initial
	}
	switch {
	case bounds.StageRange:
		return profile.refusal(ExecutionFeatureUnsupported, "stage_range", start, "stage_range")
	case bounds.RangeHandoff:
		return profile.refusal(ExecutionFeatureUnsupported, "stage_range", start, "range_handoff")
	case profile.policy == placementProfileNamed && def != nil && bounds.TargetState != "" && !def.States[bounds.TargetState].Terminal:
		return profile.refusal(ExecutionFeatureUnsupported, "stage_range", bounds.TargetState, "target_state")
	default:
		return nil
	}
}

func CheckLeaseExecution(lease TaskLease) (ExecutionMode, error) {
	return CheckLeaseExecutionWithProfile(compatibilityPlacementProfile(lease.Run.Placement), lease)
}

// CheckLeaseExecutionWithProfile checks the lease against its attached profile.
// Named workflow leases must carry their resolved definition.
func CheckLeaseExecutionWithProfile(profile PlacementExecutionProfile, lease TaskLease) (ExecutionMode, error) {
	if profile.policy == placementProfileMissing || profile.capabilities.Name != lease.Run.Placement {
		return "", &ExecutionPlacementError{Reason: ExecutionPlacementUnsupported, Placement: lease.Run.Placement}
	}
	var def *process.ProcessDefinition
	var bounds ExecutionPlacementBounds
	patched := lease.Workflow.HasStageOverrides()
	if patched != (lease.Contract.ExecutionSettingsVersion == StageOverridesVersion) || patched && (lease.Workflow.ProcessYAML == "" || profile.IsNamed()) {
		return "", profile.refusal(ExecutionContractUnsupported, "stage_overrides_v1", "", "")
	}
	if lease.Workflow != nil {
		bounds.StartState, bounds.TargetState = lease.Workflow.StartState, lease.Workflow.TargetState
		raw := []byte(lease.Workflow.ProcessYAML)
		if len(raw) == 0 && profile.policy == placementProfileNamed {
			return "", profile.refusal(ExecutionContractUnsupported, "resolved_workflow", bounds.StartState, "process_yaml")
		}
		if len(raw) != 0 {
			parsed, err := lease.Workflow.EffectiveDefinition()
			if err != nil {
				if profile.policy != placementProfileNamed && !lease.Contract.HasExecutionSettings() && !executionDeclaration(raw) {
					return ExecutionModeWithProfile(profile, nil, lease.Contract, bounds)
				}
				return "", err
			}
			def = parsed
		}
	}
	return ExecutionModeWithProfile(profile, def, lease.Contract, bounds)
}

func (c TaskContract) CloneExecutionSettings() TaskContract {
	c.ExecutorOptions = maps.Clone(c.ExecutorOptions)
	c.ExecutorDefaults = c.ExecutorDefaults.Clone()
	return c
}

func executionDeclaration(data []byte) bool {
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil || len(document.Content) == 0 {
		return false
	}
	field := func(node *yaml.Node, key string) *yaml.Node {
		if node.Kind != yaml.MappingNode {
			return nil
		}
		for i := 0; i < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
		return nil
	}
	states := field(document.Content[0], "states")
	if states == nil || states.Kind != yaml.SequenceNode {
		return false
	}
	for _, state := range states.Content {
		if field(state, "execution") != nil || field(state, "outputs") != nil || field(state, "artifact_hook") != nil {
			return true
		}
	}
	return false
}

func (c TaskContract) HasExecutionSettings() bool {
	return c.ExecutionSettingsVersion != 0 || c.ExecutorDefaults != nil || c.ExecutorOptions != nil
}

// stageRequirement is shared by admission and the stage-entry backstop.
// Preserve artifact-first reason precedence for stages declaring both features.
func stageRequirement(state process.State) (reason, capability, field string) {
	if len(state.Outputs) > 0 {
		return "ARTIFACT_PLACEMENT_UNSUPPORTED", "artifact_hooks_v1", "outputs"
	}
	if state.Execution != nil {
		return ExecutionPlacementUnsupported, "stage_execution_settings", "execution"
	}
	return "", "", ""
}

// CheckStagePlacement checks the stage against the built-in placement profiles.
func CheckStagePlacement(placement string, state process.State) error {
	return CheckStagePlacementWithProfile(compatibilityPlacementProfile(placement), state)
}

// CheckStagePlacementWithProfile enforces the attached profile at stage entry.
func CheckStagePlacementWithProfile(profile PlacementExecutionProfile, state process.State) error {
	switch profile.policy {
	case placementProfileMissing, placementProfileUnattached:
		return checkUnattachedStage(profile, state)
	case placementProfileNamed:
		if err := checkNamedStageFeatures(profile, state); err != nil {
			return err
		}
		return checkNamedWorkflowVersions(profile, ExecutionSettingsVersion)
	default:
		return nil
	}
}

func checkNamedStageFeatures(profile PlacementExecutionProfile, state process.State) error {
	version := profile.capabilities.ArtifactHooksVersion
	if version == 0 && len(state.Outputs) > 0 {
		return profile.refusal("ARTIFACT_PLACEMENT_UNSUPPORTED", "artifact_hooks_v1", state.Name, "outputs")
	}
	if state.ArtifactHook != nil && (version == 0 || state.ArtifactHook.Version != version) {
		return profile.refusal("ARTIFACT_PLACEMENT_UNSUPPORTED", "artifact_hooks_v1", state.Name, "artifact_hook")
	}
	return checkStageExecutionFeatures(profile, state.Name, state.Execution)
}

func checkUnattachedStage(profile PlacementExecutionProfile, state process.State) error {
	reason, capability, field := stageRequirement(state)
	if reason != "" {
		return profile.refusal(reason, capability, state.Name, field)
	}
	if profile.policy == placementProfileMissing || profile.capabilities.Name != "" {
		return profile.refusal(ExecutionPlacementUnsupported, "", state.Name, "")
	}
	return nil
}

func checkStageExecutionFeatures(profile PlacementExecutionProfile, state string, e *process.ExecutionSettings) error {
	if e == nil {
		return nil
	}
	capabilities := profile.capabilities
	var field string
	switch {
	case !capabilities.SessionAffinity && e.SessionAffinity != "":
		field = "execution.session_affinity"
	case !capabilities.IndependentStageIdentity && e.IndependentOf != "":
		field = "execution.independent_of"
	case !capabilities.ContextTransfer && e.ContextTransfer == "run_log":
		field = "execution.context_transfer"
	}
	// Keep the legacy diagnostic precedence for simultaneous future settings.
	if !capabilities.CapacityFallback && (e.FallbackModelsSet || (profile.policy == placementProfileNamed && e.FallbackModels != nil)) {
		field = "execution.fallback_models"
	}
	if !capabilities.CapacityFallback && e.CapacityFallback != nil {
		field = "execution.capacity_fallback"
	}
	if field != "" {
		return profile.refusal(ExecutionFeatureUnsupported, field, state, field)
	}
	return nil
}

// CheckStageExecution checks the stage's selected mode before any stage effect.
func CheckStageExecution(mode ExecutionMode, placement string, state process.State) error {
	return CheckStageExecutionWithProfile(mode, compatibilityPlacementProfile(placement), state)
}

// CheckStageExecutionWithProfile is the stage-entry backstop for admitted runs.
func CheckStageExecutionWithProfile(mode ExecutionMode, profile PlacementExecutionProfile, state process.State) error {
	if err := CheckStagePlacementWithProfile(profile, state); err != nil {
		return err
	}
	if profile.policy == placementProfileNamed {
		if mode != ExecutionStaged {
			return profile.refusal(ExecutionContractUnsupported, "execution_settings_v1", state.Name, "execution")
		}
		return nil
	}
	if _, capability, field := stageRequirement(state); mode == ExecutionLegacy && capability != "" {
		return profile.refusal(ExecutionContractUnsupported, capability, state.Name, field)
	}
	return nil
}

// CheckArtifactStagePlacement retains the original exported entry point.
func CheckArtifactStagePlacement(placement string, state process.State) error {
	return CheckArtifactStagePlacementWithProfile(compatibilityPlacementProfile(placement), state)
}

// CheckArtifactStagePlacementWithProfile uses the same stage-entry policy as
// CheckStagePlacementWithProfile.
func CheckArtifactStagePlacementWithProfile(profile PlacementExecutionProfile, state process.State) error {
	return CheckStagePlacementWithProfile(profile, state)
}
