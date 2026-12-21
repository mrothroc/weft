package daemonproto

import (
	"encoding/json"
	"slices"
)

const MethodTaskAdhocScope = "task_adhoc_scope"
const MethodTaskAdhocCancel = "task_adhoc_cancel"

type AdhocAttachmentScope struct {
	Audience          string `json:"audience"`
	ProviderNamespace string `json:"provider_namespace"`
	StoreID           string `json:"store_id"`
	ProviderPartition string `json:"provider_partition"`
	SourceRoot        string `json:"source_root"`
}

func (s AdhocEffectScope) Attachment() AdhocAttachmentScope {
	return AdhocAttachmentScope{s.Audience, s.ProviderNamespace, s.StoreID, s.ProviderPartition, s.SourceRoot}
}

func (s AdhocAttachmentScope) Task(task, lifetime, generation string) AdhocEffectScope {
	return AdhocEffectScope{s.Audience, s.ProviderNamespace, s.StoreID, s.ProviderPartition, task, lifetime, generation, s.SourceRoot}
}

type AdhocContractParams struct {
	Version int `json:"version"`
}
type AdhocContractResult struct {
	Version             int    `json:"version"`
	ProviderIncarnation string `json:"provider_incarnation"`
	Supported           bool   `json:"supported"`
	ReferenceVersion    int    `json:"reference_version"`
	OperationVersion    int    `json:"operation_version"`
	AdhocAttachmentScope
	Admission string   `json:"admission"`
	Retention string   `json:"retention"`
	Methods   []string `json:"methods"`
}
type AdhocScopeParams struct {
	Version       int                  `json:"version"`
	TaskRef       string               `json:"task_ref"`
	ExpectedScope AdhocAttachmentScope `json:"expected_scope"`
}
type AdhocScopeResult struct {
	Version int `json:"version"`
	AdhocEffectScope
}

func NewAdhocContractResult(scope AdhocAttachmentScope, incarnation string) AdhocContractResult {
	return AdhocContractResult{Version: 2, ProviderIncarnation: incarnation, Supported: true, ReferenceVersion: 1, OperationVersion: 2, AdhocAttachmentScope: scope, Admission: "host-issued-reference-v1", Retention: "authority-lifetime", Methods: AdhocEffectMethods()}
}

func AdhocEffectMethods() []string {
	return []string{MethodTaskAdhocContract, MethodTaskAdhocAttach, MethodTaskAdhocScope, MethodTaskAdhocReserve, MethodTaskAdhocApply, MethodTaskAdhocInspect, MethodTaskAdhocRelease, MethodTaskAdhocCancel}
}

func DecodeAdhocContractParams(raw json.RawMessage) (AdhocContractParams, error) {
	p, err := DecodeLifecycle[AdhocContractParams](raw, func(v any) (bool, bool) { x, ok := v.(AdhocContractParams); return ok && x.Version == 2, ok })
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_required")
	}
	return p, nil
}
func DecodeAdhocContractResult(raw json.RawMessage) (AdhocContractResult, error) {
	p, err := DecodeLifecycle[AdhocContractResult](raw, func(v any) (bool, bool) {
		x, ok := v.(AdhocContractResult)
		return ok && x.Version == 2 && ValidAdhocNonce(x.ProviderIncarnation) && x.Supported && x.ReferenceVersion == 1 && x.OperationVersion == 2 && validAdhocScope(x.Task("scope", "scope", "1")) && x.Admission == "host-issued-reference-v1" && x.Retention == "authority-lifetime" && (slices.Equal(x.Methods, AdhocEffectMethods()) || slices.Equal(x.Methods, append(AdhocEffectMethods(), MethodTaskAdhocAuditedRelease))), ok
	})
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_required")
	}
	return p, nil
}
func DecodeAdhocScopeParams(raw json.RawMessage) (AdhocScopeParams, error) {
	p, err := DecodeLifecycle[AdhocScopeParams](raw, func(v any) (bool, bool) {
		x, ok := v.(AdhocScopeParams)
		return ok && x.Version == 2 && adhocID(x.TaskRef) && validAdhocScope(x.ExpectedScope.Task(x.TaskRef, "scope", "1")), ok
	})
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return p, nil
}
func DecodeAdhocScopeResult(raw json.RawMessage, request AdhocScopeParams) (AdhocScopeResult, error) {
	p, err := DecodeLifecycle[AdhocScopeResult](raw, func(v any) (bool, bool) {
		x, ok := v.(AdhocScopeResult)
		return ok && x.Version == 2 && validAdhocScope(x.AdhocEffectScope) && x.Attachment() == request.ExpectedScope && x.TaskRef == request.TaskRef, ok
	})
	if err != nil {
		return p, AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	return p, nil
}
func DecodeAdhocEffectRequest(method string, raw json.RawMessage) (AdhocEffectParams, error) {
	p, err := DecodeAdhocEffectParams(raw)
	if err != nil {
		return p, err
	}
	valid := false
	switch method {
	case MethodTaskAdhocReserve:
		valid = p.Operation.Kind == "reserve"
	case MethodTaskAdhocRelease:
		valid = p.Operation.Kind == "release"
	case MethodTaskAdhocAuditedRelease:
		valid = p.Operation.Kind == AdhocAuditedRelease
	case MethodTaskAdhocApply:
		valid = p.Operation.Kind != "reserve" && p.Operation.Kind != "release" && p.Operation.Kind != AdhocAuditedRelease
	case MethodTaskAdhocInspect:
		valid = true
	}
	if !valid {
		return p, AdhocReferenceFailure("adhoc_reference_invalid")
	}
	return p, nil
}
