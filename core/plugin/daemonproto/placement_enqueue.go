package daemonproto

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

const (
	MaxPlacementTaskSpecBytes       = 1 << 20
	MaxPlacementImageSelectionBytes = 256
)

// Placement label keys. Enqueue bodies carry project_root so a provider can
// scope lease routing to the matching source root, and dispatch_mode to mark
// push admission. These are label keys; the dispatch-mode refusal rule
// (DispatchModeRule) and the project_root workspace kind
// (ExternalEffectWorkspaceProject) merely share their spelling.
const (
	PlacementLabelProjectRoot  = "project_root"
	PlacementLabelDispatchMode = "dispatch_mode"
)

// PlacementEnqueueRequest is the closed named placement body in EnqueueParams.
type PlacementEnqueueRequest struct {
	EnqueueAdmissionFacts
	Contract       EnqueueContract        `json:"contract"`
	Workflow       *executor.WorkflowSpec `json:"workflow,omitempty"`
	WorkflowSHA256 string                 `json:"workflow_sha256,omitempty"`
	ImageSelection string                 `json:"image_selection,omitempty"`
}

func (p PlacementEnqueueRequest) MarshalJSON() ([]byte, error) {
	type request PlacementEnqueueRequest
	return json.Marshal(struct {
		request
		RequiredEngine string `json:"required_engine,omitempty"`
	}{request(p), p.RequiredEngine})
}

// DecodePlacementEnqueueParams validates both the inherited envelope and the
// named closed request against the pinned descriptor. Workflow policy is
// applied separately by the caller using the negotiated execution profile.
func DecodePlacementEnqueueParams(raw json.RawMessage, expected PlacementProviderContractResult) (EnqueueParams, PlacementEnqueueRequest, error) {
	var p EnqueueParams
	if !validPlacementContract(expected, expected.Placement) {
		return p, PlacementEnqueueRequest{}, placementContractMismatch()
	}
	if err := decodeNonNullPlacementObject(raw, &p); err != nil {
		return p, PlacementEnqueueRequest{}, err
	}
	// The named envelope has no lifecycle authority or legacy executor list.
	if !hasOnlyPlacementFields(raw, []string{"run_contract_version", "request", "available_executors", "expected_dedup_namespace_id", "request_digest"}) ||
		p.RunContractVersion != expected.RunContractVersion || p.AvailableExecutors == nil || len(p.AvailableExecutors) != 0 ||
		p.ExpectedDedupNamespaceID != expected.DedupNamespaceID || !ValidLifecycleDigest(p.RequestDigest) {
		return p, PlacementEnqueueRequest{}, invalidPlacementParams("invalid named enqueue envelope")
	}
	digest, err := DispatchRequestDigest(p.Request)
	if err != nil || p.RequestDigest != digest {
		return p, PlacementEnqueueRequest{}, LifecycleInvalid("acceptance_digest")
	}
	body, err := DecodePlacementEnqueueRequest(p.Request, expected)
	return p, body, err
}

func DecodePlacementEnqueueRequest(raw json.RawMessage, expected PlacementProviderContractResult) (PlacementEnqueueRequest, error) {
	var p PlacementEnqueueRequest
	if !validPlacementContract(expected, expected.Placement) {
		return p, placementContractMismatch()
	}
	if err := decodeNonNullPlacementObject(raw, &p); err != nil {
		return p, err
	}
	if _, err := decodeEnqueueAdmissionFacts(raw, expected.Placement); err != nil {
		return p, err
	}
	if p.Run.PredecessorRunID != "" || !validPlacementText(p.Run.RunID, 512) || !validPlacementText(p.AdmissionKey, 512) ||
		!validPlacementText(p.TaskID, 512) || len(p.TaskSpec) == 0 || len(p.TaskSpec) > MaxPlacementTaskSpecBytes || !json.Valid(p.TaskSpec) ||
		!validPlacementSourceRoot(p.Labels[PlacementLabelProjectRoot]) {
		return p, invalidPlacementParams("invalid named enqueue identity or task input")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return p, invalidPlacementParams("invalid named enqueue body")
	}
	if fields["required_engine"] != nil {
		if _, ok := expected.ExecutorDefaults[p.RequiredEngine]; !ok {
			return p, invalidPlacementParams("executor is outside the pinned catalogue")
		}
	}
	if fields["image_selection"] != nil && !ValidPlacementImageSelection(p.ImageSelection) {
		return p, invalidPlacementParams("invalid image selection")
	}
	if err := ValidatePlacementExecutionContract(fields["contract"], expected); err != nil {
		return p, err
	}
	if p.Workflow == nil {
		if fields["workflow_sha256"] != nil {
			return p, invalidPlacementParams("flat run cannot carry a workflow digest")
		}
	} else {
		sum := sha256.Sum256([]byte(p.Workflow.ProcessYAML))
		if p.Workflow.HasStageOverrides() || !placementWorkflowFieldsValid(p.Workflow) || p.WorkflowSHA256 != hex.EncodeToString(sum[:]) {
			return p, invalidPlacementParams("workflow, explicit bounds and digest must match")
		}
	}
	return p, nil
}

func DecodePlacementEnqueueResult(raw json.RawMessage, request EnqueueParams, expected PlacementProviderContractResult) (EnqueueResult, error) {
	var p EnqueueResult
	if err := decodeNonNullPlacementObject(raw, &p); err != nil {
		return p, err
	}
	if !hasOnlyPlacementFields(raw, []string{"run_contract_version", "admission_key", "run_admission", "status", "dedup_namespace_id"}) ||
		!validPlacementContract(expected, expected.Placement) || request.ExpectedDedupNamespaceID != expected.DedupNamespaceID {
		return p, LifecycleInvalid("acceptance_receipt")
	}
	facts, err := decodeEnqueueAdmissionFacts(request.Request, expected.Placement)
	if err != nil {
		return p, err
	}
	return DecodeEnqueueResultForNamespace(raw, facts.AdmissionKey, facts.Run, expected.DedupNamespaceID)
}

// ValidPlacementImageSelection is the one rule for an opaque image reference,
// shared by provider ingress and the host's pre-effect check.
func ValidPlacementImageSelection(value string) bool {
	return len(value) <= MaxPlacementImageSelectionBytes && opaquePlacementRefPattern.MatchString(value)
}

// Check presence after strict decoding, including empty legacy-only members.
func hasOnlyPlacementFields(raw json.RawMessage, keys []string) bool {
	var fields map[string]json.RawMessage
	if len(raw) > transport.DefaultMaxFrameBytes || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	for name := range fields {
		if !slices.Contains(keys, name) {
			return false
		}
	}
	return true
}

func validPlacementSourceRoot(root string) bool {
	return validPlacementText(root, 4096) && filepath.IsAbs(root) && filepath.Clean(root) == root
}

func validPlacementEnqueueContract(raw json.RawMessage, expected PlacementProviderContractResult) error {
	var p EnqueueContract
	if err := decodeNonNullPlacementObject(raw, &p); err != nil {
		return err
	}
	if !hasOnlyPlacementFields(raw, []string{"execution_settings_version", "executor_options", "executor_defaults", "execution_timeout", "revision_budget", "gate_names", "workspace_mode", "model"}) {
		return invalidPlacementParams("unsupported named enqueue contract member")
	}
	duration, err := time.ParseDuration(p.ExecutionTimeout)
	if err != nil || duration < 0 || p.RevisionBudget < 0 || (p.WorkspaceMode != "" && p.WorkspaceMode != "worktree") {
		return invalidPlacementParams("invalid named execution constraints")
	}
	left, le := json.Marshal(p.ExecutorDefaults)
	right, re := json.Marshal(expected.ExecutorDefaults)
	if p.ExecutionSettingsVersion != expected.ExecutionSettingsVersion || le != nil || re != nil || !bytes.Equal(left, right) {
		return invalidPlacementParams("execution settings differ from the pinned catalogue")
	}
	return nil
}
