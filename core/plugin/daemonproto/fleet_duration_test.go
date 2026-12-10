package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func fleetCodecFixtures() (WorkerLeaseParams, WorkerLeaseResult) {
	request := WorkerLeaseParams{
		RunContractVersion: 1, ProcessDrainVersion: ProcessDrainRecoveryVersion,
		ProcessHost: ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)},
	}
	lease := promotedLeaseFixture()
	lease.ExecutionID = "execution"
	CaptureWorkerLeaseSelection(&lease, request.ProcessDrainVersion, request.ProcessHost)
	return request, lease
}

func fleetJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestFleetLeaseDurationCodec(t *testing.T) {
	request, base := fleetCodecFixtures()
	for _, tc := range []struct {
		name   string
		result FleetLeaseResult
		want   bool
	}{
		{"no_work", FleetLeaseResult{Version: 1, NoWork: true}, true},
		{"task_backed", FleetLeaseResult{Version: 1, Grant: &base, Remaining: time.Second}, true},
		{"taskless", FleetLeaseResult{Version: 1, Grant: func() *WorkerLeaseResult {
			lease := base
			lease.TaskID, lease.TaskSpec = "", nil
			return &lease
		}(), Remaining: time.Second}, true},
		{"ambiguous_empty", FleetLeaseResult{Version: 1}, false},
		{"ambiguous_grant", FleetLeaseResult{Version: 1, NoWork: true, Grant: &base, Remaining: time.Second}, false},
		{"no_work_with_duration", FleetLeaseResult{Version: 1, NoWork: true, Remaining: time.Second}, false},
		{"missing_duration", FleetLeaseResult{Version: 1, Grant: &base}, false},
		{"negative_duration", FleetLeaseResult{Version: 1, Grant: &base, Remaining: -time.Nanosecond}, false},
		{"above_ttl", FleetLeaseResult{Version: 1, Grant: &base, Remaining: base.LeaseTimeout + 1}, false},
		{"unsupported_version", FleetLeaseResult{Version: 2, Grant: &base, Remaining: time.Second}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeFleetLeaseResult(fleetJSON(t, tc.result), request)
			if !tc.want {
				if err == nil {
					t.Fatal("accepted invalid fleet lease discriminator or duration")
				}
				return
			}
			if err != nil {
				t.Fatalf("decode valid fleet lease: %v", err)
			}
			if got.NoWork != tc.result.NoWork || got.Remaining != tc.result.Remaining {
				t.Fatal("fleet lease lost its discriminator or remaining duration")
			}
			if tc.result.Grant != nil && (got.Grant == nil || got.Grant.TaskID != tc.result.Grant.TaskID || !got.Grant.Run.Equal(base.Run)) {
				t.Fatal("fleet lease lost the exact grant or taskless selection")
			}
		})
	}

	for _, tc := range []struct {
		name string
		edit func(*WorkerLeaseResult)
	}{
		{"provider_credential", func(grant *WorkerLeaseResult) { grant.TaskToken = "provider-secret" }},
		{"wrong_selection_echo", func(grant *WorkerLeaseResult) { grant.ProcessHost.BootID = strings.Repeat("c", 64) }},
		{"wrong_generation", func(grant *WorkerLeaseResult) { grant.Run.Lease.Generation = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := base
			tc.edit(&grant)
			raw := fleetJSON(t, FleetLeaseResult{Version: 1, Grant: &grant, Remaining: time.Second})
			if _, err := DecodeFleetLeaseResult(raw, request); err == nil {
				t.Fatal("accepted invalid fleet lease selection")
			}
		})
	}
	t.Run("explicit_empty_credential_member", func(t *testing.T) {
		raw := fleetJSON(t, FleetLeaseResult{Version: 1, Grant: &base, Remaining: time.Second})
		raw = json.RawMessage(strings.Replace(string(raw), `"grant":{`, `"grant":{"task_token":"",`, 1))
		if _, err := DecodeFleetLeaseResult(raw, request); err == nil {
			t.Fatal("accepted a provider credential member on the fleet wire")
		}
	})
	t.Run("absolute_deadline", func(t *testing.T) {
		raw := `{"version":1,"no_work":true,"expires_at":"2026-12-05T00:00:00Z"}`
		if _, err := DecodeFleetLeaseResult(json.RawMessage(raw), request); err == nil {
			t.Fatal("accepted a wall-clock expiry on a fleet lease")
		}
	})
}

func TestFleetAckCodecs(t *testing.T) {
	_, lease := fleetCodecFixtures()
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{
		ExecutionID: "execution", TaskID: lease.TaskID, Run: lease.Run, Lease: lease.Run.Lease,
	})
	binding := BindingFromContext(ctx)
	checkPromotedWorkerCodec(t, "effect", FleetWorkerAck{Version: 1, WorkerExecutionBinding: binding},
		func(raw json.RawMessage) (FleetWorkerAck, error) {
			return DecodeFleetWorkerAck(raw, binding)
		})
	renewal := FleetRenewalAck{FleetWorkerAck: FleetWorkerAck{Version: 1, WorkerExecutionBinding: binding}, Remaining: time.Second}
	checkPromotedWorkerCodec(t, "renewal", renewal,
		func(raw json.RawMessage) (FleetRenewalAck, error) {
			return DecodeFleetRenewalAck(raw, binding)
		})

	for _, tc := range []struct {
		name string
		edit func(FleetRenewalAck) json.RawMessage
	}{
		{"missing_binding", func(ack FleetRenewalAck) json.RawMessage {
			ack.WorkerExecutionBinding = WorkerExecutionBinding{}
			return fleetJSON(t, ack)
		}},
		{"wrong_attempt", func(ack FleetRenewalAck) json.RawMessage {
			run := *ack.Run
			run.Attempt++
			ack.Run = &run
			return fleetJSON(t, ack)
		}},
		{"case_alias", func(ack FleetRenewalAck) json.RawMessage {
			return json.RawMessage(strings.Replace(string(fleetJSON(t, ack)), `"remaining_ns"`, `"Remaining_NS"`, 1))
		}},
		{"absolute_expiry", func(ack FleetRenewalAck) json.RawMessage {
			raw := fleetJSON(t, ack)
			return json.RawMessage(`{"expires_at":"2026-12-05T00:00:00Z",` + string(raw[1:]))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeFleetRenewalAck(tc.edit(renewal), binding); err == nil {
				t.Fatal("accepted malformed fleet renewal acknowledgment")
			}
		})
	}
}
