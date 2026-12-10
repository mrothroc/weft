package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func guardedEnvelopeTest(t *testing.T) []byte {
	t.Helper()
	request := json.RawMessage(`{"admission_key":"provider-key","run_admission":{"run_id":"run","dispatched_at":"2026-10-01T00:00:00Z","placement":"pool"},"task_id":"task","task_spec":"e30=","required_engine":"codex","labels":{"project_root":"/project"},"contract":{"execution_timeout":"30m"}}`)
	digest, err := DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"run_contract_version": 1, "request": request, "available_executors": []string{"codex"}, "expected_dedup_namespace_id": "namespace", "lifecycle_binding": json.RawMessage(lifecycleTestBinding), "lifecycle_handle": json.RawMessage(lifecycleTestHandle), "acceptance_effect_id": "acceptance-effect", "request_digest": digest, "session_ownership_token": "ownership-token"})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func TestDispatchGuardedEnqueueVocabulary(t *testing.T) {
	raw := guardedEnvelopeTest(t)
	if _, err := DecodeEnqueueParams(raw); err != nil {
		t.Fatalf("new guarded envelope rejected: %v", err)
	}
}

func TestDispatchGuardedEnqueueAuthorityBoundaries(t *testing.T) {
	raw := guardedEnvelopeTest(t)
	if _, err := DecodeGuardedEnqueueParams(raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"lifecycle_binding", "lifecycle_handle", "acceptance_effect_id", "request_digest", "session_ownership_token", "expected_dedup_namespace_id"} {
		for _, mode := range []string{"absent", "null"} {
			t.Run(key+"/"+mode, func(t *testing.T) {
				var object map[string]json.RawMessage
				if err := json.Unmarshal(raw, &object); err != nil {
					t.Fatal(err)
				}
				if mode == "absent" {
					delete(object, key)
				} else {
					object[key] = json.RawMessage("null")
				}
				malformed, err := json.Marshal(object)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = DecodeGuardedEnqueueParams(malformed); err == nil {
					t.Fatal("incomplete guarded authority admitted")
				}
			})
		}
	}
	for _, malformed := range [][]byte{append(append([]byte{}, raw...), []byte(" {}")...), []byte(strings.Replace(string(raw), `"acceptance_effect_id":`, `"acceptance_effect_id":"duplicate","acceptance_effect_id":`, 1)), []byte(strings.Replace(string(raw), `"lifecycle_handle":`, `"Lifecycle_Handle":`, 1))} {
		if _, err := DecodeGuardedEnqueueParams(malformed); err == nil {
			t.Fatal("ambiguous guarded original admitted")
		}
	}
}

func TestDispatchGuardedEnqueueResultRequiresExactReceipt(t *testing.T) {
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
	receipt := DispatchLifecycleReceipt{Version: 1, Binding: *request.LifecycleBinding, EffectID: request.AcceptanceEffectID, Kind: "acceptance", CommandDigest: digest, AppliedGeneration: "1", Result: "applied", AcknowledgedAt: facts.Run.DispatchedAt, RequestDigest: request.RequestDigest, RunAdmission: &facts.Run}
	result := EnqueueResult{RunContractVersion: 1, AdmissionKey: facts.AdmissionKey, RunAdmission: facts.Run, Status: "accepted", DedupNamespaceID: request.ExpectedDedupNamespaceID, LifecycleReceipt: &receipt}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeGuardedEnqueueResult(raw, request); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"missing", "effect", "binding", "digest", "generation", "namespace", "run"} {
		t.Run(mode, func(t *testing.T) {
			candidate := result
			r := receipt
			candidate.LifecycleReceipt = &r
			switch mode {
			case "missing":
				candidate.LifecycleReceipt = nil
			case "effect":
				r.EffectID = "foreign-effect"
			case "binding":
				r.Binding.SessionID = "foreign-session"
			case "digest":
				r.RequestDigest = strings.Repeat("f", 64)
			case "generation":
				r.AppliedGeneration = "2"
			case "namespace":
				candidate.DedupNamespaceID = "foreign-namespace"
			case "run":
				run := facts.Run
				run.RunID = "foreign-run"
				r.RunAdmission = &run
			}
			malformed, e := json.Marshal(candidate)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = DecodeGuardedEnqueueResult(malformed, request); e == nil {
				t.Fatal("unverified acceptance receipt admitted")
			}
		})
	}
	assertKeys(t, request, []string{"run_contract_version", "request", "available_executors", "expected_dedup_namespace_id", "lifecycle_binding", "lifecycle_handle", "acceptance_effect_id", "request_digest", "session_ownership_token"})
	assertKeys(t, result, []string{"run_contract_version", "admission_key", "run_admission", "status", "dedup_namespace_id", "lifecycle_receipt"})
}
