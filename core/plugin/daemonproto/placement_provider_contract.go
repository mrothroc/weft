package daemonproto

import (
	"bytes"
	"encoding/json"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
)

const (
	MethodPlacementProviderContract = "placement_provider_contract"
	MethodPlacementUploadWorkspace  = "placement_upload_workspace"
	MethodPlacementTerminalReceipt  = "placement_terminal_receipt"
	PlacementProviderContractV1     = "placement-provider-v1"
)

type PlacementProviderContractParams struct {
	Placement string `json:"placement"`
}

// PlacementProviderContractResult is pinned with the authenticated component
// and transport. Its flags describe the remote contract, never grant authority.
type PlacementProviderContractResult struct {
	Placement                string                             `json:"placement"`
	Contract                 string                             `json:"contract"`
	RunContractVersion       int                                `json:"run_contract_version"`
	WorkerRunContractVersion int                                `json:"worker_run_contract_version"`
	ExecutionSettingsVersion int                                `json:"execution_settings_version"`
	RunStateVersion          int                                `json:"run_state_version"`
	DelegatedGatesVersion    int                                `json:"delegated_gates_version"`
	ArtifactHooksVersion     int                                `json:"artifact_hooks_version"`
	ManagedWorkspace         bool                               `json:"managed_workspace"`
	SessionAffinity          bool                               `json:"session_affinity"`
	IndependentStageIdentity bool                               `json:"independent_stage_identity"`
	StageRange               bool                               `json:"stage_range"`
	ContextTransfer          bool                               `json:"context_transfer"`
	CapacityFallback         bool                               `json:"capacity_fallback"`
	OutsideDecision          bool                               `json:"outside_decision"`
	DedupNamespaceID         string                             `json:"dedup_namespace_id"`
	ExecutorDefaults         executor.ExecutionSettingsSnapshot `json:"executor_defaults"`
}

func DecodePlacementProviderContractParams(raw json.RawMessage) (PlacementProviderContractParams, error) {
	var p PlacementProviderContractParams
	if err := decodeNonNullPlacementObject(raw, &p); err != nil {
		return p, err
	}
	if !coreplugin.ValidPlacementName(p.Placement) {
		return p, invalidPlacementParams("invalid named placement")
	}
	return p, nil
}

func DecodePlacementProviderContractResult(raw json.RawMessage, expected PlacementProviderContractParams) (PlacementProviderContractResult, error) {
	var p PlacementProviderContractResult
	if err := decodeNonNullPlacementObject(raw, &p); err != nil {
		return p, err
	}
	if !validPlacementContract(p, expected.Placement) {
		return p, invalidPlacementParams("unsupported placement provider contract")
	}
	return p, nil
}

func validPlacementContract(p PlacementProviderContractResult, expected string) bool {
	if !coreplugin.ValidPlacementName(expected) || p.Placement != expected || p.Contract != PlacementProviderContractV1 ||
		p.RunContractVersion != RunContractVersion || p.WorkerRunContractVersion != WorkerRunContractVersion ||
		p.ExecutionSettingsVersion != executor.ExecutionSettingsVersion || p.RunStateVersion != 1 ||
		p.DelegatedGatesVersion != 1 || p.ArtifactHooksVersion != 0 || !p.ManagedWorkspace ||
		p.SessionAffinity || p.IndependentStageIdentity || p.StageRange || p.ContextTransfer || p.CapacityFallback ||
		!validPlacementText(p.DedupNamespaceID, 512) || len(p.ExecutorDefaults) == 0 {
		return false
	}
	for name, value := range p.ExecutorDefaults {
		if !validPlacementText(name, 128) || !validPlacementText(value.Adapter, 128) {
			return false
		}
	}
	return true
}

func invalidPlacementParams(message string) error { return Error(CodeInvalidParams, message) }

func decodePlacementObject(raw json.RawMessage, out any) error {
	object := bytes.TrimSpace(raw)
	if len(object) == 0 || object[0] != '{' || jsonstrict.Decode(raw, out, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes)) != nil {
		return invalidPlacementParams("invalid placement wire object")
	}
	return nil
}

// Named request members are optional by absence only. Check open maps and
// optional scalars alike because encoding/json accepts null at both boundaries.
func decodeNonNullPlacementObject(raw json.RawMessage, out any) error {
	if err := decodePlacementObject(raw, out); err != nil {
		return err
	}
	var tree any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&tree) != nil || placementContainsNull(tree) {
		return invalidPlacementParams("null placement wire member")
	}
	return nil
}

func placementContainsNull(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case map[string]any:
		for _, item := range v {
			if placementContainsNull(item) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if placementContainsNull(item) {
				return true
			}
		}
	}
	return false
}

func placementWorkflowFieldsValid(workflow *executor.WorkflowSpec) bool {
	return validPlacementText(workflow.ProcessName, 512) && validPlacementText(workflow.StartState, 512) &&
		validPlacementText(workflow.TargetState, 512) && strings.TrimSpace(workflow.ProcessYAML) != ""
}

func placementContractMismatch() error {
	return invalidPlacementParams("placement contract mismatch")
}
