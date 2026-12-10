package daemonproto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func recoveryHostFixture() public.ProcessHostIdentity {
	return public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
}

func recoveryEnvelopeJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestProcessRecoveryEnvelopeSelection(t *testing.T) {
	host := recoveryHostFixture()
	lease := contractLease()
	lease.ProcessDrainVersion, lease.ProcessHost = 1, host
	resolve := WorkerResolveRunBindingResult{RunContractVersion: 1, Run: lease.Run, ProcessDrainVersion: 1, ProcessHost: host}
	for _, tc := range []struct {
		name   string
		value  any
		decode func(json.RawMessage) error
	}{
		{"lease_request", public.WorkerLeaseParams{RunContractVersion: 1, ProcessDrainVersion: 1, ProcessHost: host}, func(raw json.RawMessage) error { _, err := public.DecodeWorkerLeaseParamsForRecovery(raw); return err }},
		{"resolve_request", WorkerResolveRunBindingParams{RunContractVersion: 1, ExecutionID: "execution", Lease: lease.Run.Lease, ProcessDrainVersion: 1, ProcessHost: host}, func(raw json.RawMessage) error {
			_, err := DecodeWorkerResolveRunBindingParamsForRecovery(raw)
			return err
		}},
		{"lease_result", lease, func(raw json.RawMessage) error { _, err := public.DecodeWorkerLeaseForRecovery(raw); return err }},
		{"resolve_result", resolve, func(raw json.RawMessage) error {
			_, err := DecodeWorkerResolveRunBindingResultForRecovery(raw, lease.Run.Lease)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := recoveryEnvelopeJSON(t, tc.value)
			if err := tc.decode(raw); err != nil {
				t.Fatalf("valid selected envelope: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			for key, variants := range map[string][]json.RawMessage{
				"process_drain_version": {nil, json.RawMessage("null"), json.RawMessage("0"), json.RawMessage("2")},
				"process_host":          {nil, json.RawMessage("null"), json.RawMessage(`{}`), json.RawMessage(`{"scope_id":"bad","boot_id":"bad"}`)},
			} {
				for i, replacement := range variants {
					copy := make(map[string]json.RawMessage, len(fields))
					for k, value := range fields {
						copy[k] = value
					}
					if replacement == nil {
						delete(copy, key)
					} else {
						copy[key] = replacement
					}
					if err := tc.decode(recoveryEnvelopeJSON(t, copy)); err == nil {
						t.Errorf("accepted unselected envelope: member=%s variant=%d", key, i)
					}
				}
			}
		})
	}
	for _, raw := range []string{"", "null", "{}"} {
		if _, err := public.DecodeWorkerLease([]byte(raw)); err != nil {
			t.Errorf("no-work compatibility: %v", err)
		}
	}
}

func TestProcessRecoveryCustomEncoders(t *testing.T) {
	host := recoveryHostFixture()
	for _, keyed := range []bool{false, true} {
		lease := contractLease()
		lease.ProcessDrainVersion, lease.ProcessHost = 1, host
		if keyed {
			lease.Run.ProviderAdmissionKey = "admission"
		}
		resolved := WorkerResolveRunBindingResult{RunContractVersion: 1, Run: lease.Run, ProcessDrainVersion: 1, ProcessHost: host}
		for _, value := range []any{lease, resolved} {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(recoveryEnvelopeJSON(t, value), &fields); err != nil {
				t.Fatal(err)
			}
			if string(fields["process_drain_version"]) != "1" || string(fields["process_host"]) != string(recoveryEnvelopeJSON(t, host)) {
				t.Errorf("%T custom encoder lost selection (keyed=%v)", value, keyed)
			}
			if len(fields["run_binding"]) == 0 || len(fields["run_contract_version"]) == 0 {
				t.Fatal("custom encoder lost run framing")
			}
		}
	}
}

func TestProcessRecoveryListSelection(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"include_process_drains":true}`, `{"include_process_drains":true,"include_process_recovery":true}`} {
		if _, err := DecodeWorkerListParams([]byte(raw)); err != nil {
			t.Errorf("valid listing request: %v", err)
		}
	}
	for _, raw := range []string{`{"include_process_recovery":true}`, `{"include_process_drains":false,"include_process_recovery":true}`, `{"include_process_recovery":null}`, `{"include_process_drains":null}`} {
		if _, err := DecodeWorkerListParams([]byte(raw)); err == nil {
			t.Errorf("accepted invalid recovery opt-in: %s", raw)
		}
	}
	if got := string(recoveryEnvelopeJSON(t, WorkerListParams{})); got != "{}" {
		t.Fatal("plain listing acquired unsolicited keys")
	}
}

func TestProcessRecoveryEnvelopePins(t *testing.T) {
	for _, value := range []any{public.WorkerLeaseParams{}, public.WorkerLeaseResult{}, WorkerResolveRunBindingParams{}, WorkerResolveRunBindingResult{}} {
		typ := reflect.TypeOf(value)
		for _, field := range []struct {
			name, tag string
			typ       reflect.Type
		}{
			{"ProcessDrainVersion", "process_drain_version", reflect.TypeOf(int(0))},
			{"ProcessHost", "process_host", reflect.TypeOf(public.ProcessHostIdentity{})},
		} {
			got, ok := typ.FieldByName(field.name)
			if !ok || got.Type != field.typ || got.Tag.Get("json") != field.tag {
				t.Errorf("%s.%s changed", typ.Name(), field.name)
			}
		}
	}
	field, ok := reflect.TypeOf(WorkerListParams{}).FieldByName("IncludeProcessRecovery")
	if !ok || field.Type.Kind() != reflect.Bool || field.Tag.Get("json") != "include_process_recovery,omitempty" {
		t.Fatal("recovery opt-in declaration changed")
	}
}

func TestProcessRecoveryOptedListing(t *testing.T) {
	host := recoveryHostFixture()
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	count := uint64(0)
	evidence := json.RawMessage(`{"nonce":"launch","leader":{"pid":0,"parent_pid":0,"group":0,"birth":"","nonce":"","zombie":false},"owned":[],"joined":false,"not_started":true,"drain_known":true}`)
	var launch public.ProcessLaunchRecord
	launch.Nonce, launch.Phase, launch.Uncertainty, launch.OutageCount = "launch", "finished", "none", &count
	if err := json.Unmarshal(evidence, &launch.Evidence); err != nil {
		t.Fatal(err)
	}
	record := public.ProcessRecoveryRecord{Version: 1, Host: host, Launches: []public.ProcessLaunchRecord{launch}}
	body := struct {
		Version  int                          `json:"version"`
		Host     public.ProcessHostIdentity   `json:"host"`
		Launches []public.ProcessLaunchRecord `json:"launches"`
	}{record.Version, record.Host, record.Launches}
	digest, err := public.DispatchRequestDigest(recoveryEnvelopeJSON(t, body))
	if err != nil {
		t.Fatal(err)
	}
	record.Digest = digest
	status := public.WorkerProcessDrainStatus{Provider: "provider", TaskID: "task", LeaseID: strings.Repeat("c", 64), State: "held_unknown", ExecutionCorrelation: "unavailable", HoldID: "hold", HoldRevision: 1, ObservedAt: now, HeldAt: &now, Drain: &public.ProcessDrain{State: "unknown"}, Recovery: &record}
	status.Drain.Evidence = append(status.Drain.Evidence, *launch.Evidence)
	listing := WorkerListResult{ObservedAt: &now, Workers: []WorkerListItem{{WorkerID: "worker", ProcessDrainMode: "hold_v1", ProcessDrains: []public.WorkerProcessDrainStatus{status}}}}
	raw := recoveryEnvelopeJSON(t, listing)
	got, err := DecodeWorkerListResultForRecovery(raw)
	if err != nil || len(got.Workers) != 1 || len(got.Workers[0].ProcessDrains) != 1 || got.Workers[0].ProcessDrains[0].Recovery == nil {
		t.Fatalf("valid recovery listing lost snapshot: %v", err)
	}
	plain, err := DecodeWorkerListResult(raw, true)
	if err == nil && len(plain.Workers) == 1 && len(plain.Workers[0].ProcessDrains) == 1 && plain.Workers[0].ProcessDrains[0].State != "invalid_entry" {
		t.Fatal("drains-only decoder accepted unsolicited recovery")
	}
	listing.Workers[0].ProcessDrains[0].Recovery.Digest = strings.Repeat("d", 64)
	bad, err := DecodeWorkerListResultForRecovery(recoveryEnvelopeJSON(t, listing))
	if err != nil || len(bad.Workers) != 1 || len(bad.Workers[0].ProcessDrains) != 1 || bad.Workers[0].ProcessDrains[0].State != "invalid_entry" {
		t.Fatalf("malformed recovery was not visible as invalid_entry: %v", err)
	}
}
