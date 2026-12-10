package daemonproto

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestProviderAdmissionKeyWire(t *testing.T) {
	if _, err := public.DecodeWorkerLeaseParams([]byte(`{"run_contract_version":2}`)); err != nil {
		t.Fatalf("current worker cannot negotiate version 2: %v", err)
	}
	const binding = `{"run_id":"run-fixture","attempt":1,"dispatched_at":"2026-10-29T00:00:00Z","placement":"pool","lease":{"lease_token":"token-fixture","lease_generation":"grant-fixture"}}`
	for _, v := range []int{1, 2} {
		raw := []byte(`{"run_contract_version":` + strconv.Itoa(v) + `,"run_binding":` + binding + `,"lease_token":"token-fixture","lease_generation":"grant-fixture","task_id":"item-fixture","lease_timeout":1000000000}`)
		if v == 2 {
			raw = []byte(strings.Replace(string(raw), `"run_id":"run-fixture"`, `"provider_admission_key":"opaque-key","run_id":"run-fixture"`, 1))
		}
		if _, err := public.DecodeWorkerLease(raw); err != nil {
			t.Fatalf("v%d lease refused: %v", v, err)
		}
		var decoded public.WorkerLeaseResult
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		saved, err := json.Marshal(WorkerResolveRunBindingResult{RunContractVersion: v, Run: decoded.Run})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = DecodeWorkerResolveRunBindingResult(saved, decoded.Run.Lease); err != nil {
			t.Fatal("saved binding refused", err)
		}
		if v == 1 {
			for _, key := range []string{`"provider_admission_key":"opaque-key",`, `"provider_admission_key":"",`, `"provider_admission_key":null,`} {
				bad := strings.Replace(string(raw), `"run_id":"run-fixture"`, key+`"run_id":"run-fixture"`, 1)
				if _, err = public.DecodeWorkerLease([]byte(bad)); err == nil {
					t.Fatal("key present in v1 accepted")
				}
			}
		}
		if v == 2 {
			for _, key := range []string{`null`, `42`, `"opaque-key","provider_admission_key":"other"`} {
				bad := strings.Replace(string(saved), `"provider_admission_key":"opaque-key"`, `"provider_admission_key":`+key, 1)
				if _, err = DecodeWorkerResolveRunBindingResult([]byte(bad), decoded.Run.Lease); err == nil {
					t.Fatal("bad saved key framing accepted")
				}
			}
			for _, bad := range []string{
				strings.Replace(string(raw), `"run_contract_version":2`, `"run_contract_version":1`, 1),
				strings.Replace(string(raw), `"provider_admission_key":"opaque-key"`, `"provider_admission_key":null`, 1),
				strings.Replace(string(raw), `"provider_admission_key":"opaque-key"`, `"provider_admission_key":42`, 1),
				strings.Replace(string(raw), `"provider_admission_key":"opaque-key"`, `"provider_admission_key":"opaque-key","provider_admission_key":"other"`, 1),
			} {
				if _, err := public.DecodeWorkerLease(json.RawMessage(bad)); err == nil {
					t.Fatal("malformed or v1 key framing accepted")
				}
			}
		}
	}
}

func TestProviderAdmissionKeyEchoStrictness(t *testing.T) {
	lease := contractLease()
	lease.Run.ProviderAdmissionKey = "accepted-key"
	lease.RunContractVersion = 2
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: lease.Run, ExecutionID: "execution-fixture", Lease: lease.Run.Lease, TaskID: lease.TaskID})
	echo := public.BindingFromContext(ctx)
	raw, err := json.Marshal(LeaseTokenParams{WorkerExecutionBinding: echo, LeaseToken: lease.LeaseToken})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeWorkerAckParams(raw); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(string(raw), `"run_contract_version":2`, `"run_contract_version":1`, 1), strings.Replace(string(raw), `"provider_admission_key":"accepted-key"`, `"provider_admission_key":null`, 1), strings.Replace(string(raw), `"provider_admission_key":"accepted-key"`, `"provider_admission_key":true`, 1), strings.Replace(string(raw), `"provider_admission_key":"accepted-key"`, `"provider_admission_key":"accepted-key","provider_admission_key":"other"`, 1)} {
		if _, err = DecodeWorkerAckParams([]byte(bad)); err == nil {
			t.Fatal("bad key echo accepted")
		}
	}
	missing := echo
	missing.Run = nil
	raw, err = json.Marshal(missing)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = public.DecodeWorkerRenewParams(raw); err == nil {
		t.Fatal("v2 renewal omitted key-bearing binding")
	}
	lease.Run.ProviderAdmissionKey = ""
	ctx = executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: lease.Run, ExecutionID: "execution-fixture", Lease: lease.Run.Lease})
	raw, err = json.Marshal(public.BindingFromContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "provider_admission_key") || strings.Contains(string(raw), "run_contract_version") {
		t.Fatal("legacy echo shape changed")
	}
}
