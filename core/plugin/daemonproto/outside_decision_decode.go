package daemonproto

import (
	"encoding/json"
	"wefthq.dev/weft/core/executor"
)

func DecodeOutsideDecisionAdmissionIdentity(raw json.RawMessage) (OutsideDecisionAdmissionIdentity, error) {
	return decodeOutsideDecision[OutsideDecisionAdmissionIdentity](raw)
}
func DecodeOutsideDecisionWorkerSource(raw json.RawMessage) (OutsideDecisionWorkerSource, error) {
	return decodeOutsideDecision[OutsideDecisionWorkerSource](raw)
}
func DecodeOutsideDecisionAdhocSource(raw json.RawMessage) (OutsideDecisionAdhocSource, error) {
	return decodeOutsideDecision[OutsideDecisionAdhocSource](raw)
}
func DecodeOutsideDecisionSource(raw json.RawMessage) (OutsideDecisionSource, error) {
	return decodeOutsideDecision[OutsideDecisionSource](raw)
}
func DecodeOutsideDecisionWorkerAuthority(raw json.RawMessage) (OutsideDecisionWorkerAuthority, error) {
	return decodeOutsideDecision[OutsideDecisionWorkerAuthority](raw)
}
func DecodeOutsideDecisionAdhocAuthority(raw json.RawMessage) (OutsideDecisionAdhocAuthority, error) {
	return decodeOutsideDecision[OutsideDecisionAdhocAuthority](raw)
}
func DecodeOutsideDecisionAuthority(raw json.RawMessage) (OutsideDecisionAuthority, error) {
	return decodeOutsideDecision[OutsideDecisionAuthority](raw)
}
func DecodeOutsideDecisionHistoryReader(raw json.RawMessage) (OutsideDecisionHistoryReader, error) {
	return decodeOutsideDecision[OutsideDecisionHistoryReader](raw)
}
func DecodeOutsideDecisionContractParams(raw json.RawMessage) (OutsideDecisionContractParams, error) {
	return decodeOutsideDecision[OutsideDecisionContractParams](raw)
}
func DecodeOutsideDecisionContractResult(raw json.RawMessage) (OutsideDecisionContractResult, error) {
	return decodeOutsideDecision[OutsideDecisionContractResult](raw)
}
func DecodeOutsideDecisionContextParams(raw json.RawMessage) (OutsideDecisionContextParams, error) {
	return decodeOutsideDecision[OutsideDecisionContextParams](raw)
}
func DecodeOutsideDecisionEntity(raw json.RawMessage) (OutsideDecisionEntity, error) {
	return decodeOutsideDecision[OutsideDecisionEntity](raw)
}
func DecodeOutsideDecisionView(raw json.RawMessage) (OutsideDecisionView, error) {
	return decodeOutsideDecision[OutsideDecisionView](raw)
}
func DecodeOutsideDecisionContextResult(raw json.RawMessage) (OutsideDecisionContextResult, error) {
	return decodeOutsideDecision[OutsideDecisionContextResult](raw)
}
func DecodeOutsideDecisionInventoryParams(raw json.RawMessage) (OutsideDecisionInventoryParams, error) {
	return decodeOutsideDecision[OutsideDecisionInventoryParams](raw)
}
func DecodeOutsideDecisionInventoryResult(raw json.RawMessage) (OutsideDecisionInventoryResult, error) {
	return decodeOutsideDecision[OutsideDecisionInventoryResult](raw)
}
func DecodeOutsideDecisionPublishParams(raw json.RawMessage) (OutsideDecisionPublishParams, error) {
	return decodeOutsideDecision[OutsideDecisionPublishParams](raw)
}
func DecodeOutsideDecisionPublicationReceipt(raw json.RawMessage) (OutsideDecisionPublicationReceipt, error) {
	return decodeOutsideDecision[OutsideDecisionPublicationReceipt](raw)
}
func DecodeOutsideDecisionPublishResult(raw json.RawMessage) (OutsideDecisionPublishResult, error) {
	return decodeOutsideDecision[OutsideDecisionPublishResult](raw)
}
func DecodeOutsideDecisionPublicationReadParams(raw json.RawMessage) (OutsideDecisionPublicationReadParams, error) {
	return decodeOutsideDecision[OutsideDecisionPublicationReadParams](raw)
}
func DecodeOutsideDecisionPublicationReadResult(raw json.RawMessage) (OutsideDecisionPublicationReadResult, error) {
	return decodeOutsideDecision[OutsideDecisionPublicationReadResult](raw)
}
func DecodeOutsideDecisionSelectionAuthorizeParams(raw json.RawMessage) (OutsideDecisionSelectionAuthorizeParams, error) {
	p, err := decodeOutsideDecision[OutsideDecisionSelectionAuthorizeParams](raw)
	if err == nil && p.Authority.Worker != nil {
		err = executor.RequireProviderAdmissionKey(p.Authority.Worker.Run)
	}
	return p, err
}
func DecodeOutsideDecisionSelectionReceipt(raw json.RawMessage) (OutsideDecisionSelectionReceipt, error) {
	return decodeOutsideDecision[OutsideDecisionSelectionReceipt](raw)
}
func DecodeOutsideDecisionSelectionAuthorizeResult(raw json.RawMessage) (OutsideDecisionSelectionAuthorizeResult, error) {
	return decodeOutsideDecision[OutsideDecisionSelectionAuthorizeResult](raw)
}
func DecodeOutsideDecisionSelectionReadParams(raw json.RawMessage) (OutsideDecisionSelectionReadParams, error) {
	return decodeOutsideDecision[OutsideDecisionSelectionReadParams](raw)
}
func DecodeOutsideDecisionSelectionReadResult(raw json.RawMessage) (OutsideDecisionSelectionReadResult, error) {
	return decodeOutsideDecision[OutsideDecisionSelectionReadResult](raw)
}

func DecodeOutsideDecisionRequest(method string, raw json.RawMessage) (any, error) {
	switch method {
	case MethodOutsideDecisionContract:
		return DecodeOutsideDecisionContractParams(raw)
	case MethodOutsideDecisionContext:
		return DecodeOutsideDecisionContextParams(raw)
	case MethodOutsideDecisionInventory:
		return DecodeOutsideDecisionInventoryParams(raw)
	case MethodOutsideDecisionPublish:
		return DecodeOutsideDecisionPublishParams(raw)
	case MethodOutsideDecisionPublicationRead:
		return DecodeOutsideDecisionPublicationReadParams(raw)
	case MethodOutsideDecisionSelectionAuthorize:
		return DecodeOutsideDecisionSelectionAuthorizeParams(raw)
	case MethodOutsideDecisionSelectionRead:
		return DecodeOutsideDecisionSelectionReadParams(raw)
	default:
		return nil, LifecycleInvalid("outside_decision_method")
	}
}
