package daemonproto

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

// RunContractVersion preserves the frozen admission wire contract.
const RunContractVersion = 1

// WorkerRunContractVersion is negotiated independently, once per acquisition.
const WorkerRunContractVersion = 2
const MethodRunContract = "run_contract"
const MethodEnqueue = "enqueue"

// RunContractResult explicitly opts a provider into durable admission and grant identity.
type RunContractResult struct {
	StageOverridesVersion    int    `json:"stage_overrides_version,omitempty"`
	ExecutionSettingsVersion int    `json:"execution_settings_version,omitempty"`
	RunStateVersion          int    `json:"run_state_version,omitempty"`
	PoolArtifactHooksVersion int    `json:"pool_artifact_hooks_version,omitempty"`
	Version                  int    `json:"version"`
	PoolAdmission            bool   `json:"pool_admission"`
	RunBinding               bool   `json:"run_binding"`
	PoolAdmissionDedup       string `json:"pool_admission_dedup,omitempty"`
	DedupNamespaceID         string `json:"dedup_namespace_id,omitempty"`
}

const PoolAdmissionDedupContract = "same-key-same-digest-retained-v1"

func DecodeRunContractResult(raw json.RawMessage) (RunContractResult, error) {
	var p RunContractResult
	var complete struct {
		StageOverridesVersion    json.RawMessage `json:"stage_overrides_version,omitempty"`
		ExecutionSettingsVersion json.RawMessage `json:"execution_settings_version,omitempty"`
		RunStateVersion          json.RawMessage `json:"run_state_version,omitempty"`
		PoolArtifactHooksVersion json.RawMessage `json:"pool_artifact_hooks_version,omitempty"`
		Version                  int             `json:"version"`
		PoolAdmission            bool            `json:"pool_admission"`
		RunBinding               bool            `json:"run_binding"`
		Dedup                    json.RawMessage `json:"pool_admission_dedup,omitempty"`
		Namespace                string          `json:"dedup_namespace_id,omitempty"`
	}
	if err := jsonstrict.Decode(raw, &complete); err != nil {
		return p, fmt.Errorf("decode run_contract: %w", err)
	}
	p = RunContractResult{Version: complete.Version, PoolAdmission: complete.PoolAdmission, RunBinding: complete.RunBinding, DedupNamespaceID: complete.Namespace}
	for _, version := range []struct {
		raw    json.RawMessage
		target *int
	}{
		{complete.StageOverridesVersion, &p.StageOverridesVersion},
		{complete.ExecutionSettingsVersion, &p.ExecutionSettingsVersion},
		{complete.RunStateVersion, &p.RunStateVersion},
		{complete.PoolArtifactHooksVersion, &p.PoolArtifactHooksVersion},
	} {
		if len(version.raw) == 0 {
			continue
		}
		if err := json.Unmarshal(version.raw, version.target); err != nil || *version.target != 1 {
			return p, fmt.Errorf("unsupported pool execution capability version")
		}
	}
	fields := map[string]json.RawMessage{}
	if len(complete.Dedup) > 0 {
		fields["pool_admission_dedup"] = complete.Dedup
	}

	if value, ok := fields["pool_admission_dedup"]; ok && string(value) != "false" {
		if err := json.Unmarshal(value, &p.PoolAdmissionDedup); err != nil {
			return p, fmt.Errorf("decode run_contract dedup: %w", err)
		}
	}
	if p.Version != RunContractVersion || !p.PoolAdmission || !p.RunBinding {
		return p, fmt.Errorf("run_contract v1 with pool_admission and run_binding is required")
	}
	if value, ok := fields["pool_admission_dedup"]; ok && string(value) != "false" {
		if string(value) == "null" || p.PoolAdmissionDedup != PoolAdmissionDedupContract {
			return p, fmt.Errorf("invalid pool_admission_dedup attestation")
		}
		if strings.TrimSpace(p.DedupNamespaceID) == "" || len(p.DedupNamespaceID) > 512 {
			return p, fmt.Errorf("dedup attestation requires bounded durable namespace")
		}
	}
	return p, nil
}

// EnqueueParams keeps the canonical dispatch request opaque to avoid a dependency cycle.
// DecodeEnqueueParams validates its admission before provider storage is opened.
type EnqueueParams struct {
	LifecycleBinding         *DispatchLifecycleBinding `json:"lifecycle_binding,omitempty"`
	LifecycleHandle          *DispatchLifecycleHandle  `json:"lifecycle_handle,omitempty"`
	AcceptanceEffectID       string                    `json:"acceptance_effect_id,omitempty"`
	RequestDigest            string                    `json:"request_digest,omitempty"`
	SessionOwnershipToken    string                    `json:"session_ownership_token,omitempty"`
	RunContractVersion       int                       `json:"run_contract_version"`
	Request                  json.RawMessage           `json:"request"`
	AvailableExecutors       []string                  `json:"available_executors"`
	ExpectedDedupNamespaceID string                    `json:"expected_dedup_namespace_id,omitempty"`
}

type EnqueueResult struct {
	LifecycleReceipt   *DispatchLifecycleReceipt `json:"lifecycle_receipt,omitempty"`
	RunContractVersion int                       `json:"run_contract_version"`
	AdmissionKey       string                    `json:"admission_key"`
	RunAdmission       executor.RunAdmission     `json:"run_admission"`
	Status             string                    `json:"status"`
	DedupNamespaceID   string                    `json:"dedup_namespace_id,omitempty"`
}

// strictProjectError maps a strict Project failure to the coordinated-upgrade
// protocol error; the rule is carried only when the cause is a *jsonstrict.Error.
func strictProjectError(err error) *transport.ProtocolError {
	pe := ErrorWithKind(CodeInvalidParams, err.Error(), "strict_json_upgrade_required")
	var strict *jsonstrict.Error
	if errors.As(err, &strict) {
		pe.Details["rule"] = strict.Rule
	}
	return pe
}

func DecodeEnqueueParams(raw json.RawMessage) (EnqueueParams, error) {
	var p EnqueueParams
	if err := DecodeParams(raw, &p, "enqueue"); err != nil {
		return p, err
	}
	if len(p.ExpectedDedupNamespaceID) > 512 || p.ExpectedDedupNamespaceID != "" && strings.TrimSpace(p.ExpectedDedupNamespaceID) == "" {
		return p, Error(CodeInvalidParams, "invalid expected dedup namespace")
	}
	if p.RunContractVersion != RunContractVersion {
		return p, Error(CodeInvalidParams, "enqueue requires run_contract_version 1")
	}
	var facts struct {
		AdmissionKey   string                 `json:"admission_key"`
		Run            executor.RunAdmission  `json:"run_admission"`
		TaskID         string                 `json:"task_id"`
		TaskSpec       []byte                 `json:"task_spec"`
		RequiredEngine string                 `json:"required_engine"`
		Contract       json.RawMessage        `json:"contract"`
		Workflow       *executor.WorkflowSpec `json:"workflow,omitempty"`
	}

	if err := jsonstrict.Project(p.Request, &facts, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return p, strictProjectError(err)
	}
	if strings.TrimSpace(facts.AdmissionKey) == "" || facts.Run.Validate() != nil || facts.Run.DispatchedAt.IsZero() || facts.Run.Placement != "pool" {
		return p, Error(CodeInvalidParams, "enqueue requires complete pool run_admission and admission_key")
	}
	if strings.TrimSpace(facts.TaskID) == "" || (len(facts.TaskSpec) > 0 && !json.Valid(facts.TaskSpec)) {
		return p, Error(CodeInvalidParams, "enqueue requires task_id and valid task_spec")
	}
	var contract struct {
		ExecutionTimeout         string                             `json:"execution_timeout"`
		ExecutionSettingsVersion int                                `json:"execution_settings_version"`
		ExecutorOptions          map[string]string                  `json:"executor_options"`
		ExecutorDefaults         executor.ExecutionSettingsSnapshot `json:"executor_defaults"`
	}
	if err := jsonstrict.Project(facts.Contract, &contract, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return p, strictProjectError(err)
	}
	if _, err := executor.CheckLeaseExecution(executor.TaskLease{Run: executor.RunBinding{Placement: "pool"}, Workflow: facts.Workflow, Contract: executor.TaskContract{ExecutionSettingsVersion: contract.ExecutionSettingsVersion, ExecutorOptions: contract.ExecutorOptions, ExecutorDefaults: contract.ExecutorDefaults}}); err != nil {
		return p, ExecutionRefusal(err)
	}
	if err := ValidatePoolExecutionContract(facts.Contract); err != nil {
		return p, err
	}
	if _, err := time.ParseDuration(contract.ExecutionTimeout); err != nil {
		return p, Error(CodeInvalidParams, "enqueue requires valid execution_timeout")
	}
	if strings.TrimSpace(facts.RequiredEngine) == "" {
		return p, Error(CodeInvalidParams, "enqueue requires required_engine")
	}
	return p, nil
}

// DecodeEnqueueParamsForPlacement validates the existing envelope for a
// registered, pinned placement descriptor.
func DecodeEnqueueParamsForPlacement(raw json.RawMessage, expected PlacementProviderContractResult) (EnqueueParams, error) {
	p, _, err := DecodePlacementEnqueueParams(raw, expected)
	return p, err
}

func DecodeEnqueueResult(raw json.RawMessage, key string, admission executor.RunAdmission) (EnqueueResult, error) {
	var p EnqueueResult
	if err := DecodeClosed(raw, &p); err != nil {
		return p, err
	}
	if p.RunContractVersion != RunContractVersion || p.Status != "accepted" || p.AdmissionKey != key || p.RunAdmission.RunID != admission.RunID || !p.RunAdmission.DispatchedAt.Equal(admission.DispatchedAt) || p.RunAdmission.Placement != admission.Placement || p.RunAdmission.PredecessorRunID != admission.PredecessorRunID || p.RunAdmission.Validate() != nil {
		return p, fmt.Errorf("enqueue admission acknowledgment mismatch")
	}
	return p, nil
}

// DecodeEnqueueResultForNamespace verifies acceptance in the exact negotiated ledger.
func DecodeEnqueueResultForNamespace(raw json.RawMessage, key string, admission executor.RunAdmission, namespace string) (EnqueueResult, error) {
	p, err := DecodeEnqueueResult(raw, key, admission)
	if err != nil {
		return p, err
	}
	if namespace != "" && p.DedupNamespaceID != namespace {
		return p, fmt.Errorf("enqueue dedup namespace acknowledgment mismatch")
	}
	return p, nil
}
