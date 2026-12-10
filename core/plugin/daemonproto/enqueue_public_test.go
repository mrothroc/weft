package daemonproto

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func requireEnqueueProtocolError(t *testing.T, err error, code, kind string) *transport.ProtocolError {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Code != code || pe.ErrorKind() != kind {
		t.Fatalf("want typed %s/%s, got %T: %v", code, kind, err, err)
	}
	return pe
}

func publicAcceptanceFixture(t *testing.T) (EnqueueParams, EnqueueResult) {
	t.Helper()
	request, err := DecodeGuardedEnqueueParams(guardedEnvelopeTest(t))
	if err != nil {
		t.Fatal(err)
	}
	facts, err := DecodeEnqueueAdmissionFacts(request.Request)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := DispatchAcceptanceDigest(*request.LifecycleBinding, request.RequestDigest)
	if err != nil {
		t.Fatal(err)
	}
	receipt := DispatchLifecycleReceipt{
		Version: 1, Binding: *request.LifecycleBinding, EffectID: request.AcceptanceEffectID,
		Kind: "acceptance", CommandDigest: digest, AppliedGeneration: "1", Result: "applied",
		AcknowledgedAt: facts.Run.DispatchedAt, RequestDigest: request.RequestDigest, RunAdmission: &facts.Run,
	}
	return request, EnqueueResult{RunContractVersion: 1, AdmissionKey: facts.AdmissionKey, RunAdmission: facts.Run,
		Status: "accepted", DedupNamespaceID: request.ExpectedDedupNamespaceID, LifecycleReceipt: &receipt}
}

func acceptanceJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func addEnqueueUnknown(raw []byte) json.RawMessage {
	return append(append([]byte{}, raw[:len(raw)-1]...), []byte(`,"unknown":true}`)...)
}

func TestDecodeEnqueueResultForNamespaceRejectsUnknownFieldTyped(t *testing.T) {
	request, result := publicAcceptanceFixture(t)
	raw := acceptanceJSON(t, result)
	if _, err := DecodeEnqueueResultForNamespace(raw, result.AdmissionKey, result.RunAdmission, request.ExpectedDedupNamespaceID); err != nil {
		t.Fatal(err)
	}
	// Exercise both exported entry points so strictness cannot be added only to the wrapper.
	for name, decode := range map[string]func(json.RawMessage) error{
		"base": func(raw json.RawMessage) error {
			_, err := DecodeEnqueueResult(raw, result.AdmissionKey, result.RunAdmission)
			return err
		},
		"namespace": func(raw json.RawMessage) error {
			_, err := DecodeEnqueueResultForNamespace(raw, result.AdmissionKey, result.RunAdmission, request.ExpectedDedupNamespaceID)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			pe := requireEnqueueProtocolError(t, decode(addEnqueueUnknown(raw)), CodeInvalidParams, "strict_json_upgrade_required")
			if pe.Details["rule"] != "unknown_field" {
				t.Fatalf("wrong strict rule: %+v", pe.Details)
			}
		})
	}
}

func retiredDispatchRequests() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		MethodTaskReopenForRedispatch: json.RawMessage(`{"task_id":"subject","reason":"retry","claimant":"daemon:redispatch"}`),
		MethodTaskRestoreEscalated:    json.RawMessage(`{"task_id":"subject","reason":"retry"}`),
	}
}

func TestDecodeRetiredDispatchParamsRefusesKnownMethodsTyped(t *testing.T) {
	for method, raw := range retiredDispatchRequests() {
		t.Run(method, func(t *testing.T) {
			pe := requireEnqueueProtocolError(t, DecodeRetiredDispatchParams(method, raw), "METHOD_NOT_SUPPORTED", ErrorKindLifecycleRequired)
			if pe.Details["replacement_method"] != MethodDispatchLifecycleApply {
				t.Fatalf("missing replacement: %+v", pe.Details)
			}
		})
	}
	t.Run("shared-refusal", func(t *testing.T) {
		pe := requireEnqueueProtocolError(t, RetiredDispatchMutation(), "METHOD_NOT_SUPPORTED", ErrorKindLifecycleRequired)
		if pe.Details["replacement_method"] != MethodDispatchLifecycleApply {
			t.Fatalf("missing replacement: %+v", pe.Details)
		}
	})
}

func TestDecodeRetiredDispatchParamsUnknownFieldPrecedesRetirement(t *testing.T) {
	for method, raw := range retiredDispatchRequests() {
		t.Run(method, func(t *testing.T) {
			pe := requireEnqueueProtocolError(t, DecodeRetiredDispatchParams(method, addEnqueueUnknown(raw)), CodeInvalidParams, "strict_json_upgrade_required")
			if pe.Details["rule"] != "unknown_field" {
				t.Fatalf("wrong strict rule: %+v", pe.Details)
			}
		})
	}
}

func TestDecodeGuardedEnqueueUnknownFieldsTyped(t *testing.T) {
	request, result := publicAcceptanceFixture(t)
	params := acceptanceJSON(t, request)
	acknowledgment := acceptanceJSON(t, result)
	if _, err := DecodeGuardedEnqueueResult(acknowledgment, request); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]json.RawMessage{
		"outer":   addEnqueueUnknown(params),
		"binding": json.RawMessage(strings.Replace(string(params), `"lifecycle_binding":{`, `"lifecycle_binding":{"unknown":true,`, 1)),
		"handle":  json.RawMessage(strings.Replace(string(params), `"lifecycle_handle":{`, `"lifecycle_handle":{"unknown":true,`, 1)),
	} {
		t.Run("params/"+name, func(t *testing.T) {
			_, err := DecodeGuardedEnqueueParams(raw)
			pe := requireEnqueueProtocolError(t, err, CodeInvalidParams, "strict_json_upgrade_required")
			if pe.Details["rule"] != "unknown_field" {
				t.Fatalf("wrong strict rule: %+v", pe.Details)
			}
		})
	}
	for name, raw := range map[string]json.RawMessage{
		"outer":   addEnqueueUnknown(acknowledgment),
		"receipt": json.RawMessage(strings.Replace(string(acknowledgment), `"lifecycle_receipt":{`, `"lifecycle_receipt":{"unknown":true,`, 1)),
	} {
		t.Run("result/"+name, func(t *testing.T) {
			_, err := DecodeGuardedEnqueueResult(raw, request)
			pe := requireEnqueueProtocolError(t, err, CodeInvalidParams, "strict_json_upgrade_required")
			if pe.Details["rule"] != "unknown_field" {
				t.Fatalf("wrong strict rule: %+v", pe.Details)
			}
		})
	}
}

func TestDecodeEnqueueAdmissionFactsPreservesOpenRequest(t *testing.T) {
	request, _ := publicAcceptanceFixture(t)
	original, err := DecodeEnqueueAdmissionFacts(request.Request)
	if err != nil {
		t.Fatal(err)
	}
	extended := addEnqueueUnknown(request.Request)
	facts, err := DecodeEnqueueAdmissionFacts(extended)
	if err != nil {
		t.Fatal(err)
	}
	if facts.AdmissionKey != original.AdmissionKey || facts.TaskID != original.TaskID || facts.Run != original.Run {
		t.Fatal("open field changed admission identity")
	}
	digest, err := DispatchRequestDigest(extended)
	if err != nil {
		t.Fatal(err)
	}
	if digest == request.RequestDigest {
		t.Fatal("unprojected data was not hashed")
	}
	request.Request, request.RequestDigest = extended, digest
	if _, err := DecodeGuardedEnqueueParams(acceptanceJSON(t, request)); err != nil {
		t.Fatalf("open request refused: %v", err)
	}
}

func TestDecodeDaemonResponsePreservesRetiredProtocolError(t *testing.T) {
	// Construct the existing wire error independently of the shared constructor.
	original := ErrorWithKind("METHOD_NOT_SUPPORTED", "dispatch lifecycle receipts are required", ErrorKindLifecycleRequired)
	original.Details["replacement_method"] = MethodDispatchLifecycleApply
	for method := range retiredDispatchRequests() {
		t.Run(method, func(t *testing.T) {
			raw, err := DecodeDaemonResponse(method, &transport.Response{Error: original, Result: json.RawMessage(`{"ignored":true}`)})
			pe := requireEnqueueProtocolError(t, err, "METHOD_NOT_SUPPORTED", ErrorKindLifecycleRequired)
			if pe != original || raw != nil || pe.Details["replacement_method"] != MethodDispatchLifecycleApply {
				t.Fatal("original refusal was replaced or lost")
			}
		})
	}
}
