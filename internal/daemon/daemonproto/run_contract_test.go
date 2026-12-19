package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func contractLease() daemonproto.WorkerLeaseResult {
	ref := executor.LeaseRef{Token: "token", Generation: "opaque-generation"}
	return daemonproto.WorkerLeaseResult{RunContractVersion: 1, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, TaskID: "task", Run: executor.RunBinding{RunID: "run", Attempt: 2, DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool", Lease: ref}}
}
func TestRunContractLiteralPins(t *testing.T) {
	if MethodRunContract != "run_contract" || MethodEnqueue != "enqueue" || MethodWorkerResolveRunBinding != "worker_resolve_run_binding" || RunContractVersion != 1 || WorkerRunContractVersion != 2 {
		t.Fatal("run wire vocabulary drift")
	}
	// Execution support versions are additive: absent for a legacy provider.
	assertKeys(t, RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, PoolAdmissionDedup: PoolAdmissionDedupContract, DedupNamespaceID: "namespace", ExecutionSettingsVersion: 1, RunStateVersion: 1, PoolArtifactHooksVersion: 1, StageOverridesVersion: 1}, []string{"version", "pool_admission", "run_binding", "pool_admission_dedup", "dedup_namespace_id", "execution_settings_version", "run_state_version", "pool_artifact_hooks_version", "stage_overrides_version"})
	legacy, err := json.Marshal(RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true})
	if err != nil || string(legacy) != `{"version":1,"pool_admission":true,"run_binding":true}` {
		t.Fatalf("legacy run_contract wire changed: %s %v", legacy, err)
	}
	// Revisioned receipt negotiation makes these outer fields mandatory for
	// guarded providers while the independent run identity version remains stable.
	assertKeys(t, EnqueueParams{ExpectedDedupNamespaceID: "namespace", LifecycleBinding: &daemonproto.DispatchLifecycleBinding{}, LifecycleHandle: &daemonproto.DispatchLifecycleHandle{}, AcceptanceEffectID: "effect", RequestDigest: "digest", SessionOwnershipToken: "token"}, []string{"run_contract_version", "request", "available_executors", "expected_dedup_namespace_id", "lifecycle_binding", "lifecycle_handle", "acceptance_effect_id", "request_digest", "session_ownership_token"})
	assertKeys(t, EnqueueResult{DedupNamespaceID: "namespace", LifecycleReceipt: &daemonproto.DispatchLifecycleReceipt{}}, []string{"run_contract_version", "admission_key", "run_admission", "status", "dedup_namespace_id", "lifecycle_receipt"})
	assertKeys(t, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1}, []string{"run_contract_version", "process_drain_version", "process_host"})
	assertKeys(t, WorkerResolveRunBindingParams{ProcessDrainVersion: 1}, []string{"run_contract_version", "execution_id", "lease", "process_drain_version", "process_host"})
	assertKeys(t, WorkerResolveRunBindingResult{ProcessDrainVersion: 1}, []string{"run_contract_version", "run_binding", "process_drain_version", "process_host"})
}
func TestRunContractRefusals(t *testing.T) {
	for _, raw := range []string{"", "null", "{}", `{"version":0,"pool_admission":true,"run_binding":true}`, `{"version":2,"pool_admission":true,"run_binding":true}`, `{"version":1,"pool_admission":false,"run_binding":true}`, `{"version":1,"pool_admission":true,"run_binding":false}`, `{"version":"1"}`} {
		if _, err := DecodeRunContractResult(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted old/malformed contract %s", raw)
		}
	}
	if _, err := DecodeRunContractResult(json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true}`)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"", "null", "{}", `{"run_contract_version":0}`, `{"run_contract_version":3}`, `{"run_contract_version":"1"}`} {
		if _, err := daemonproto.DecodeWorkerLeaseParams(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted old grant request %s", raw)
		}
		if _, err := DecodeEnqueueParams(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted old admission request %s", raw)
		}
	}
}
func TestRunContractLeaseRoundtripAndRefusals(t *testing.T) {
	want := contractLease()
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := daemonproto.DecodeWorkerLease(raw)
	if err != nil || !got.ToTaskLease().Run.Equal(want.Run) {
		t.Fatalf("roundtrip run=%+v error=%v", got.Run, err)
	}
	for _, mutate := range []func(*daemonproto.WorkerLeaseResult){func(p *daemonproto.WorkerLeaseResult) { p.RunContractVersion = 0 }, func(p *daemonproto.WorkerLeaseResult) { p.Run = executor.RunBinding{} }, func(p *daemonproto.WorkerLeaseResult) { p.Run.Attempt = 0 }, func(p *daemonproto.WorkerLeaseResult) { p.Run.Lease.Generation = "other" }, func(p *daemonproto.WorkerLeaseResult) { p.Run.DispatchedAt = time.Time{} }} {
		p := want
		mutate(&p)
		raw, err = json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = daemonproto.DecodeWorkerLease(raw); err == nil {
			t.Fatalf("accepted malformed lease %s", raw)
		}
	}
	for _, raw := range []string{"", "null", "{}"} {
		if _, err := daemonproto.DecodeWorkerLease(json.RawMessage(raw)); err != nil {
			t.Fatal(err)
		}
	}
}
func TestRunContractAdmissionEcho(t *testing.T) {
	run := executor.RunAdmission{RunID: "run", DispatchedAt: contractLease().Run.DispatchedAt, Placement: "pool", PredecessorRunID: "prior"}
	result := EnqueueResult{RunContractVersion: 1, AdmissionKey: "key", RunAdmission: run, Status: "accepted"}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeEnqueueResult(raw, "key", run); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*EnqueueResult){func(p *EnqueueResult) { p.RunContractVersion = 0 }, func(p *EnqueueResult) { p.AdmissionKey = "other" }, func(p *EnqueueResult) { p.RunAdmission.RunID = "other" }, func(p *EnqueueResult) { p.RunAdmission.DispatchedAt = p.RunAdmission.DispatchedAt.Add(time.Second) }, func(p *EnqueueResult) { p.RunAdmission.Placement = "other" }, func(p *EnqueueResult) { p.RunAdmission.PredecessorRunID = "other" }, func(p *EnqueueResult) { p.Status = "enqueued" }} {
		p := result
		mutate(&p)
		raw, err = json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = DecodeEnqueueResult(raw, "key", run); err == nil {
			t.Fatalf("accepted mismatched echo %s", raw)
		}
	}
}

func TestRunContractAttemptUsesExactPositiveInteger(t *testing.T) {
	raw, err := json.Marshal(contractLease())
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"0", "-1", "1.5", "18446744073709551616", `"2"`} {
		malformed := strings.Replace(string(raw), `"attempt":2`, `"attempt":`+value, 1)
		if _, err := daemonproto.DecodeWorkerLease(json.RawMessage(malformed)); err == nil {
			t.Fatalf("accepted non-positive/non-uint64 attempt %s", value)
		}
	}
	for _, partial := range []string{`{"run_contract_version":1,"task_spec":{}}`, `{"run_contract_version":1,"run_binding":{"attempt":1}}`, `{"run_contract_version":1,"required_engine":"engine"}`} {
		if _, err := daemonproto.DecodeWorkerLease(json.RawMessage(partial)); err == nil {
			t.Fatalf("partial lease treated as no work: %s", partial)
		}
	}
}

func TestDedupAttestationStrictDecoding(t *testing.T) {
	for _, value := range []string{`true`, `{}`, `123`, `"unknown-contract"`} {
		raw := json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true,"pool_admission_dedup":` + value + `,"dedup_namespace_id":"namespace"}`)
		if _, err := DecodeRunContractResult(raw); err == nil {
			t.Fatalf("unsafe attestation accepted: %s", raw)
		}
	}
}

func TestDedupNamespaceSurvivesContractDecode(t *testing.T) {
	got, err := DecodeRunContractResult(json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true,"pool_admission_dedup":"same-key-same-digest-retained-v1","dedup_namespace_id":"namespace-a"}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err = json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if value["dedup_namespace_id"] != "namespace-a" {
		t.Fatalf("namespace discarded: %s", raw)
	}
}

func TestMissingOrFalseDedupFieldCannotEnableResend(t *testing.T) {
	for _, optional := range []string{"", `,"pool_admission_dedup":false`} {
		raw := json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true,"dedup_namespace_id":"namespace"` + optional + `}`)
		got, e := DecodeRunContractResult(raw)
		if e != nil || got.PoolAdmissionDedup != "" {
			t.Fatalf("missing/false field enabled resend: %+v %v", got, e)
		}
	}
	for _, optional := range []string{`,"pool_admission_dedup":null`, `,"pool_admission_dedup":"same-key-same-digest-retained-v1","dedup_namespace_id":null`, `,"pool_admission_dedup":"same-key-same-digest-retained-v1","dedup_namespace_id":""`} {
		if _, e := DecodeRunContractResult(json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true` + optional + `}`)); e == nil {
			t.Fatalf("malformed pair accepted: %s", optional)
		}
	}
}
func TestBoundEnqueueRequiresNamespaceEcho(t *testing.T) {
	run := executor.RunAdmission{RunID: "run", DispatchedAt: contractLease().Run.DispatchedAt, Placement: "pool"}
	for _, namespace := range []string{"", "different", "expected"} {
		raw, e := json.Marshal(EnqueueResult{RunContractVersion: 1, AdmissionKey: "key", RunAdmission: run, Status: "accepted", DedupNamespaceID: namespace})
		if e != nil {
			t.Fatal(e)
		}
		_, e = DecodeEnqueueResultForNamespace(raw, "key", run, "expected")
		if (e == nil) != (namespace == "expected") {
			t.Fatalf("echo %q: %v", namespace, e)
		}
	}
}
