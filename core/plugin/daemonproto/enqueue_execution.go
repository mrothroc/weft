package daemonproto

import (
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

// ExecutionRefusal preserves a pre-execution failure across the daemon protocol.
func ExecutionRefusal(err error) error {
	var refusal *executor.ExecutionPlacementError
	if !errors.As(err, &refusal) {
		return err
	}
	return &transport.ProtocolError{Code: CodeInvalidParams, Message: refusal.Error(), Details: map[string]any{"reason": refusal.Reason, "placement": refusal.Placement, "capability": refusal.Capability, "state": refusal.State, "field": refusal.Field}}
}

func ValidatePoolExecutionContract(raw json.RawMessage) error {
	var fields struct {
		Version  json.RawMessage `json:"execution_settings_version"`
		Options  json.RawMessage `json:"executor_options"`
		Defaults json.RawMessage `json:"executor_defaults"`
	}
	if err := jsonstrict.Project(raw, &fields, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return err
	}
	if len(fields.Version) == 0 && len(fields.Options) == 0 && len(fields.Defaults) == 0 {
		return nil
	}
	var values struct {
		Version  int                                `json:"execution_settings_version"`
		Options  map[string]string                  `json:"executor_options"`
		Defaults executor.ExecutionSettingsSnapshot `json:"executor_defaults"`
	}
	if err := jsonstrict.Project(raw, &values, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return err
	}
	if (values.Version != executor.ExecutionSettingsVersion && values.Version != executor.StageOverridesVersion) || string(fields.Options) == "null" || string(fields.Defaults) == "null" {
		return ExecutionRefusal(&executor.ExecutionPlacementError{Reason: executor.ExecutionContractUnsupported, Placement: "pool", Capability: "execution_settings_v1"})
	}
	return nil
}

// ValidatePlacementExecutionContract checks the named profile's closed settings
// against the frozen executor catalogue. It confers no execution permission.
func ValidatePlacementExecutionContract(raw json.RawMessage, expected PlacementProviderContractResult) error {
	if !validPlacementContract(expected, expected.Placement) {
		return placementContractMismatch()
	}
	return validPlacementEnqueueContract(raw, expected)
}
