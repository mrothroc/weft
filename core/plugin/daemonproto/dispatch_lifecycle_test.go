package daemonproto

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

const lifecycleTestBinding = `{"authority_id":"authority","scope":"scope","admission_key":"key","provider_admission_key":"provider-key","run_id":"run","input_digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","task_id":"task","escalation_id":"","session_id":"session","preparation_id":"preparation","repo_root":"/project"}`
const lifecycleTestHandle = `{"generation":"1","claim_id":"claim","token":"private-wire-canary"}`
const lifecycleContractV1 = `{"version":1,"contract":"dispatch-lifecycle-receipts-v1","provider_namespace":"namespace","acceptance":"atomic-enqueue-v1","session_ownership":"exclusive-reservation-v1","retention":"authority-lifetime","methods":["dispatch_lifecycle_open","dispatch_lifecycle_read","dispatch_lifecycle_apply","work_session_reserve","work_session_release"]}`

func lifecycleContractV2(modes string) string {
	return strings.TrimSuffix(strings.Replace(lifecycleContractV1, `"version":1`, `"version":2`, 1), "}") + `,"guarded_dispatch_modes":` + modes + "}"
}

func lifecycleTestPayloads() map[string]string {
	bound := `"version":1,"binding":` + lifecycleTestBinding
	current := bound + `,"handle":` + lifecycleTestHandle
	return map[string]string{
		"contract params": `{"version":1}`,
		"contract result": lifecycleContractV2(`["poll"]`),
		"open params":     `{` + bound + `,"generation":"1","claim_id":"claim","ownership_token":"private-wire-canary","expected_provider_namespace":"namespace"}`,
		"open result":     `{` + current + `,"provider_namespace":"namespace"}`,
		"read params":     `{` + current + `,"expected_provider_namespace":"namespace"}`,
		"read result":     `{` + current + `,"provider_namespace":"namespace","phase":"open","receipts":[]}`,
		"reserve params":  `{"version":1,"preparation_id":"preparation","expected_provider_namespace":"namespace","begin":{"task_id":"task","repo_root":"/project","agent_id":"agent","execution_source":"enqueue","release_id":"","metadata":{}}}`,
		"reserve result":  `{"version":1,"preparation_id":"preparation","provider_namespace":"namespace","session_id":"session","ownership_token":"private-wire-canary","state":"reserved"}`,
		"release params":  `{"version":1,"preparation_id":"preparation","session_id":"session","ownership_token":"private-wire-canary","expected_provider_namespace":"namespace"}`,
		"release result":  `{"version":1,"preparation_id":"preparation","session_id":"session","provider_namespace":"namespace","state":"released"}`,
	}
}

func decodeLifecycleTestPayload(name string, raw []byte) error {
	switch name {
	case "contract params":
		_, e := DecodeDispatchLifecycleContractParams(raw)
		return e
	case "contract result":
		_, e := DecodeDispatchLifecycleContractResult(raw)
		return e
	case "open params":
		_, e := DecodeDispatchLifecycleOpenParams(raw)
		return e
	case "open result":
		_, e := DecodeDispatchLifecycleOpenResult(raw)
		return e
	case "read params":
		_, e := DecodeDispatchLifecycleReadParams(raw)
		return e
	case "read result":
		_, e := DecodeDispatchLifecycleReadResult(raw)
		return e
	case "reserve params":
		_, e := DecodeWorkSessionReserveParams(raw)
		return e
	case "reserve result":
		_, e := DecodeWorkSessionReserveResult(raw)
		return e
	case "release params":
		_, e := DecodeWorkSessionReleaseParams(raw)
		return e
	case "release result":
		_, e := DecodeWorkSessionReleaseResult(raw)
		return e
	}
	panic("unknown test boundary")
}

func TestDispatchLifecycleStrictBoundaries(t *testing.T) {
	for name, valid := range lifecycleTestPayloads() {
		t.Run(name, func(t *testing.T) {
			if e := decodeLifecycleTestPayload(name, []byte(valid)); e != nil {
				t.Fatal("canonical lifecycle shape refused", e)
			}
			version := `"version":1`
			if name == "contract result" {
				version = `"version":2`
			}
			for _, malformed := range []string{"", "null", "{}", strings.Replace(valid, version, `"version":3`, 1), strings.Replace(valid, version, version+","+version, 1), strings.Replace(valid, version, strings.Replace(version, "version", "Version", 1), 1), strings.TrimSuffix(valid, "}") + `,"private-wire-canary":true}`, valid + ` {}`} {
				if e := decodeLifecycleTestPayload(name, []byte(malformed)); e == nil {
					t.Error("malformed original admitted")
				} else if strings.Contains(e.Error(), "private-wire-canary") {
					t.Error("private diagnostic value escaped decoder")
				}
			}
			var object map[string]json.RawMessage
			if e := json.Unmarshal([]byte(valid), &object); e != nil {
				t.Fatal(e)
			}
			for field := range object {
				original := object[field]
				delete(object, field)
				raw, _ := json.Marshal(object)
				if decodeLifecycleTestPayload(name, raw) == nil {
					t.Errorf("missing required %s admitted", field)
				}
				object[field] = json.RawMessage("null")
				raw, _ = json.Marshal(object)
				if decodeLifecycleTestPayload(name, raw) == nil {
					t.Errorf("null required %s admitted", field)
				}
				object[field] = original
			}
		})
	}
}

func TestDispatchLifecycleContractModeAdvertisement(t *testing.T) {
	for _, modes := range []string{`["poll"]`, `["push"]`, `["push","poll"]`} {
		raw := lifecycleContractV2(modes)
		result, err := DecodeDispatchLifecycleContractResult([]byte(raw))
		if err != nil || result.Version != 2 {
			t.Fatalf("v2 advertisement %s refused: %v", modes, err)
		}
		assertKeys(t, result, []string{"version", "contract", "provider_namespace", "acceptance", "session_ownership", "retention", "methods", "guarded_dispatch_modes"})
		encoded, err := json.Marshal(result)
		if err != nil || !strings.Contains(string(encoded), `"guarded_dispatch_modes":`+modes) {
			t.Fatalf("mode advertisement changed on re-encoding: %s, %v", encoded, err)
		}
	}
	for _, modes := range []string{`null`, `[]`, `[null]`, `"poll"`, `[1]`, `["batch"]`, `["Poll"]`, `["poll","poll"]`} {
		if _, err := DecodeDispatchLifecycleContractResult([]byte(lifecycleContractV2(modes))); err == nil {
			t.Errorf("invalid guarded_dispatch_modes accepted: %s", modes)
		}
	}
	if _, err := DecodeDispatchLifecycleContractResult([]byte(strings.Replace(lifecycleContractV1, `"version":1`, `"version":2`, 1))); err == nil {
		t.Error("v2 contract accepted without a guarded_dispatch_modes key")
	}
}

// Remove with the task "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
func TestDispatchLifecycleV1ResultRollout(t *testing.T) {
	result, err := DecodeDispatchLifecycleContractResult([]byte(lifecycleContractV1))
	if err != nil || result.Version != 1 {
		t.Fatalf("v1 rollout result refused: %v", err)
	}
	raw, err := json.Marshal(result)
	if err != nil || strings.Contains(string(raw), "guarded_dispatch_modes") {
		t.Fatalf("v1 result gained a modes key: %s, %v", raw, err)
	}
	if _, err := DecodeDispatchLifecycleContractResult(raw); err != nil {
		t.Fatalf("v1 re-encoded result refused: %v", err)
	}
	for _, modes := range []string{`null`, `[]`, `["poll"]`} {
		v1 := strings.Replace(lifecycleContractV2(modes), `"version":2`, `"version":1`, 1)
		if _, err := DecodeDispatchLifecycleContractResult([]byte(v1)); err == nil {
			t.Errorf("v1 admitted a guarded_dispatch_modes key with value %s", modes)
		}
	}
}

func TestDispatchLifecycleRejectsV2ProbeAndReceipt(t *testing.T) {
	if _, err := DecodeDispatchLifecycleContractParams([]byte(`{"version":2}`)); err == nil {
		t.Error("v2 contract probe accepted")
	}
	receipt := DispatchLifecycleReceipt{
		Version: 1, Binding: DispatchLifecycleBinding{AuthorityID: "authority", Scope: "scope", AdmissionKey: "key", ProviderAdmissionKey: "provider-key", RunID: "run", InputDigest: strings.Repeat("a", 64), TaskID: "task", SessionID: "session", PreparationID: "preparation", RepoRoot: "/project"},
		EffectID: "effect", Kind: "seal_rejected", CommandDigest: strings.Repeat("b", 64), AppliedGeneration: "1", Result: "applied", AcknowledgedAt: time.Now().UTC(),
	}
	if !ValidateLifecycle(receipt) {
		t.Fatal("v1 receipt fixture is invalid")
	}
	receipt.Version = 2
	if ValidateLifecycle(receipt) {
		t.Error("v2 receipt accepted")
	}
}

func TestDispatchLifecycleOwnershipAndGenerationUnions(t *testing.T) {
	valid := lifecycleTestPayloads()["open params"]
	for _, generation := range []string{"0", "-1", "01", strconv.FormatUint(uint64(math.MaxInt64)+1, 10), "1.0", ""} {
		if _, e := DecodeDispatchLifecycleOpenParams([]byte(strings.Replace(valid, `"generation":"1"`, `"generation":"`+generation+`"`, 1))); e == nil {
			t.Error("noncanonical generation admitted")
		}
	}
	for _, field := range []string{"authority_id", "scope", "admission_key", "provider_admission_key", "run_id", "input_digest", "task_id", "session_id", "preparation_id", "repo_root"} {
		var object map[string]any
		if e := json.Unmarshal([]byte(valid), &object); e != nil {
			t.Fatal(e)
		}
		binding := object["binding"].(map[string]any)
		delete(binding, field)
		raw, _ := json.Marshal(object)
		if _, e := DecodeDispatchLifecycleOpenParams(raw); e == nil {
			t.Errorf("missing binding %s admitted", field)
		}
	}
	reservation := lifecycleTestPayloads()["reserve result"]
	for _, state := range []string{"bound", "transferred", "abandoned"} {
		raw := strings.Replace(reservation, `"reserved"`, `"`+state+`"`, 1)
		if _, e := DecodeWorkSessionReserveResult([]byte(raw)); e == nil {
			t.Error("incomplete ownership union admitted")
		}
		raw = strings.TrimSuffix(raw, "}") + `,"run_id":"run"`
		if state == "abandoned" {
			raw += `,"abandon_effect_id":"effect"`
		}
		if _, e := DecodeWorkSessionReserveResult([]byte(raw + "}")); e != nil {
			t.Fatal("complete ownership union refused", e)
		}
	}
	if _, e := DecodeWorkSessionReserveResult([]byte(strings.TrimSuffix(reservation, "}") + `,"run_id":"run"}`)); e == nil {
		t.Error("unexpected ownership union field admitted")
	}
}

func TestDispatchLifecycleLiteralPins(t *testing.T) {
	for got, want := range map[string]string{MethodDispatchLifecycleContract: "dispatch_lifecycle_contract", MethodDispatchLifecycleOpen: "dispatch_lifecycle_open", MethodDispatchLifecycleRead: "dispatch_lifecycle_read", MethodDispatchLifecycleApply: "dispatch_lifecycle_apply", MethodWorkSessionReserve: "work_session_reserve", MethodWorkSessionRelease: "work_session_release"} {
		if got != want {
			t.Fatal("lifecycle method literal changed")
		}
	}
	if DispatchLifecycleVersion != 1 || DispatchLifecycleContract != "dispatch-lifecycle-receipts-v1" {
		t.Fatal("lifecycle feature version changed")
	}
}
