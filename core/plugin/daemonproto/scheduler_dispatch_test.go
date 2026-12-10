package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSchedulerProducer_WireContract(t *testing.T) {
	const acquire = `{"version":2,"action":"acquire","reservation_id":"reservation-a","provider_namespace":"provider-a","repo_root":"/project","producer_id":"producer-a","request_digest":"0dc7757bcb56e0ee2d95c328fc464d94adce37333e9f9d984593e0816e384f4a","window":{"ids":["scope-a"]}}`
	const resolve = `{"version":2,"action":"resolve","reservation_id":"reservation-a","provider_namespace":"provider-a","repo_root":"/project","producer_id":"producer-a","request_digest":"0dc7757bcb56e0ee2d95c328fc464d94adce37333e9f9d984593e0816e384f4a","window":{"ids":["scope-a"]}}`
	const negative = `{"version":2,"reservation_id":"reservation-a","provider_namespace":"provider-a","repo_root":"/project","producer_id":"producer-a","request_digest":"0dc7757bcb56e0ee2d95c328fc464d94adce37333e9f9d984593e0816e384f4a","state":"sealed_no_grant","receipt_id":"receipt-a","acknowledged_at":"2026-10-01T00:00:00Z","reason":"resolved_before_grant"}`
	for _, raw := range []string{acquire, resolve} {
		t.Run(raw, func(t *testing.T) {
			request, err := DecodeSchedulerLifecycleRequest(MethodSchedulerLease, json.RawMessage(raw))
			if err != nil {
				t.Fatalf("negotiated scheduler_lease v2 request refused: %v", err)
			}
			if _, err := DecodeSchedulerLifecycleResponse(MethodSchedulerLease, request, json.RawMessage(negative)); err != nil {
				t.Fatalf("correlated durable negative refused: %v", err)
			}
			for _, field := range []string{"reservation-a", "provider-a", "/project", "producer-a", "0dc7757bcb56e0ee2d95c328fc464d94adce37333e9f9d984593e0816e384f4a"} {
				wrong := strings.Replace(negative, field, field+"-changed", 1)
				if _, err := DecodeSchedulerLifecycleResponse(MethodSchedulerLease, request, json.RawMessage(wrong)); err == nil {
					t.Errorf("uncorrelated negative accepted: %s", wrong)
				}
			}
			for _, bad := range []string{`null`, `{}`, `{"code":"NO_WORK"}`, strings.TrimSuffix(negative, "}") + `,"grant":{}}`, strings.Replace(negative, "resolved_before_grant", "timeout", 1), strings.Replace(negative, `"state":"sealed_no_grant"`, `"state":"granted"`, 1)} {
				if _, err := DecodeSchedulerLifecycleResponse(MethodSchedulerLease, request, json.RawMessage(bad)); err == nil {
					t.Errorf("unsafe negative/grant evidence accepted: %s", bad)
				}
			}
		})
	}
	for _, bad := range []string{
		strings.Replace(acquire, `"acquire"`, `"cancel"`, 1),
		strings.Replace(acquire, `"reservation-a"`, `null`, 1),
		strings.Replace(acquire, `"reservation-a"`, `""`, 1),
		strings.TrimSuffix(acquire, "}") + `,"extra":true}`,
		strings.TrimSuffix(acquire, "}") + `,"action":"resolve"}`,
	} {
		if _, err := DecodeSchedulerLifecycleRequest(MethodSchedulerLease, json.RawMessage(bad)); err == nil {
			t.Errorf("malformed v2 request accepted: %s", bad)
		}
	}
	for _, method := range []string{"scheduler_dispatch_contract", "scheduler_dispatch_transfer", "scheduler_dispatch_reconcile", "scheduler_dispatch_cancel"} {
		t.Run(method, func(t *testing.T) {
			if !IsSchedulerLifecycleMethod(method) {
				t.Fatalf("approved producer method not in public scheduler roster: %s", method)
			}
			// Empty effect requests must refuse; contract is the sole no-effect probe.
			_, err := DecodeSchedulerLifecycleRequest(method, json.RawMessage(`{"version":1}`))
			if method == "scheduler_dispatch_contract" && err != nil {
				t.Fatalf("contract probe refused: %v", err)
			}
			if method != "scheduler_dispatch_contract" && err == nil {
				t.Fatal("unbound producer effect request accepted")
			}
		})
	}
}

func TestSchedulerProducer_IntentDigestPins(t *testing.T) {
	request := SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: "reservation-a", ProviderNamespace: "provider-a", RepoRoot: "/project", ProducerID: "producer-a", Window: FrontierWindow{IDs: []string{"scope-a"}}}
	digest, err := SchedulerLeaseRequestDigest(request)
	if err != nil || digest != "0dc7757bcb56e0ee2d95c328fc464d94adce37333e9f9d984593e0816e384f4a" {
		t.Fatalf("intent digest lacks the pinned domain-separated encoding: %s %v", digest, err)
	}
	request.Action = "resolve"
	resolve, err := SchedulerLeaseRequestDigest(request)
	if err != nil || digest != resolve {
		t.Fatal("resolve changed acquire identity", resolve, err)
	}
	key, err := SchedulerAdmissionKey("provider-a", "/project", "widget-a", "occurrence-a")
	if err != nil || key != "scheduler:v1:ff9bd5a5651b8fb0834017c85a352189b93fd2d63a9227dfb4ba24f079908b34" {
		t.Fatalf("occurrence key changed framing: %s %v", key, err)
	}
}
func TestSchedulerProducer_VersionedLeaseFields(t *testing.T) {
	if _, err := DecodeSchedulerLeaseParams(json.RawMessage(`{"version":1,"window":{}}`)); err != nil {
		t.Fatal("legacy literal pin refused", err)
	}
	for _, field := range []string{"action", "reservation_id", "provider_namespace", "repo_root", "producer_id", "request_digest"} {
		raw := `{"version":1,"window":{},"` + field + `":""}`
		if _, err := DecodeSchedulerLeaseParams(json.RawMessage(raw)); err == nil {
			t.Errorf("v1 accepted v2-only field %s", field)
		}
	}
}
