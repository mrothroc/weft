package daemonproto

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
)

func schedulerWireAcquisition() SchedulerAcquisition {
	return SchedulerAcquisition{AcquisitionID: "attempt-A", TaskID: "task", RepoRoot: "/project", ProviderNamespace: "provider", Lease: SchedulerLeaseRef{Token: "private-wire-token", Generation: "1"}}
}
func TestSchedulerFencing_StrictWire(t *testing.T) {
	a := schedulerWireAcquisition()
	n := 42
	notes := "work"
	c := SchedulerLifecycleCommand{Kind: "progress", Percentage: &n, Notes: &notes}
	digest, err := SchedulerLifecycleCommandDigest(a, c)
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]any{MethodSchedulerLifecycleContract: DispatchLifecycleContractParams{Version: 1}, MethodSchedulerLease: SchedulerLeaseParams{Version: 1}, MethodSchedulerAck: SchedulerLeaseTokenParams{Version: 1, Acquisition: a}, MethodSchedulerNack: SchedulerNackParams{Version: 1, Acquisition: a, Reason: "retry"}, MethodSchedulerExtend: SchedulerExtendParams{Version: 1, Acquisition: a, By: time.Second}, MethodSchedulerLeaseLost: SchedulerLeaseLostParams{Version: 1, Acquisition: a, Reason: string(executor.LeaseLossRenewalUnavailable)}, MethodSchedulerLifecycleApply: SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: "effect", CommandDigest: digest, Command: c}}
	reason := "failed"
	failDigest, e := SchedulerLifecycleCommandDigest(a, SchedulerLifecycleCommand{Kind: "fail", Reason: &reason})
	if e != nil {
		t.Fatal(e)
	}
	inputs[MethodSchedulerFail] = SchedulerFailParams{Version: 1, Acquisition: a, Reason: reason, EffectID: "fail-effect", CommandDigest: failDigest}
	for method, p := range inputs {
		t.Run(method, func(t *testing.T) {
			raw, e := json.Marshal(p)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = DecodeSchedulerLifecycleRequest(method, raw); e != nil {
				t.Fatal("canonical request refused", e)
			}
			for _, bad := range []string{"null", "{}", string(raw) + " {}", `{"version":1,"version":1}`, strings.TrimSuffix(string(raw), "}") + `,"version":1}`, strings.TrimSuffix(string(raw), "}") + `,"unknown":1}`, strings.Replace(string(raw), `"version":1`, `"Version":1`, 1), strings.Replace(string(raw), `"version":1`, `"version":null`, 1)} {
				if _, e = DecodeSchedulerLifecycleRequest(method, []byte(bad)); e == nil {
					t.Error("malformed request admitted", bad)
				}
			}
		})
	}
	raw, _ := json.Marshal(inputs[MethodSchedulerLifecycleApply])
	for _, generation := range []string{"0", "-1", "01", strconv.FormatUint(uint64(1)<<63, 10), ""} {
		bad := strings.Replace(string(raw), `"generation":"1"`, `"generation":"`+generation+`"`, 1)
		if _, err = DecodeSchedulerLifecycleApplyParams([]byte(bad)); err == nil {
			t.Error("invalid generation admitted", generation)
		}
	}
	if _, err = DecodeSchedulerLifecycleApplyParams([]byte(strings.Replace(string(raw), `"command":{`, `"command":{"reason":"extra",`, 1))); err == nil {
		t.Fatal("non-selected union field admitted")
	}
	r := SchedulerLifecycleReceipt{Version: 1, AcquisitionID: a.AcquisitionID, TaskID: a.TaskID, ProviderNamespace: a.ProviderNamespace, AppliedGeneration: "1", Kind: "progress", EffectID: "effect", CommandDigest: digest, Result: "applied", AcknowledgedAt: time.Now().UTC()}
	result := SchedulerLifecycleApplyResult{Version: 1, Acquisition: a, Receipt: r}
	encoded, _ := json.Marshal(result)
	if _, err = DecodeSchedulerLifecycleResponse(MethodSchedulerLifecycleApply, inputs[MethodSchedulerLifecycleApply], encoded); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"null", "{}", strings.Replace(string(encoded), `"effect_id":"effect"`, `"effect_id":"other"`, 1), strings.Replace(string(encoded), `"receipt":{`, `"receipt":null,"ignored":{`, 1)} {
		if _, err = DecodeSchedulerLifecycleResponse(MethodSchedulerLifecycleApply, inputs[MethodSchedulerLifecycleApply], []byte(bad)); err == nil {
			t.Fatal("unbound result admitted", bad)
		}
	}
}
func TestSchedulerFencing_ErrorEvidence(t *testing.T) {
	a := schedulerWireAcquisition()
	encoded, err := json.Marshal(EncodeSchedulerAcquisitionFencingError(a, "replaced"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), a.Lease.Token) {
		t.Fatal("fencing response exposed bearer")
	}
	for _, fault := range []string{"valid", "map-only", "generation", "duplicate", "unknown", "token"} {
		t.Run(fault, func(t *testing.T) {
			raw := string(encoded)
			switch fault {
			case "generation":
				raw = strings.Replace(raw, `"generation":"1"`, `"generation":"2"`, 1)
			case "duplicate":
				raw = strings.Replace(raw, `"generation":"1"`, `"generation":"1","generation":"1"`, 1)
			case "unknown":
				raw = strings.Replace(raw, `"reason":"replaced"`, `"reason":"fabricated"`, 1)
			case "token":
				raw = strings.Replace(raw, `"reason":"replaced"`, `"reason":"replaced","token":"injected"`, 1)
			}
			var pe transport.ProtocolError
			if err := json.Unmarshal([]byte(raw), &pe); err != nil {
				t.Fatal(err)
			}
			var cause error = validatedLifecycleWireError(t, []byte(`{"type":"response","request_id":"request","error":`+raw+`}`))
			if fault == "map-only" {
				cause = &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
			}
			got := DecodeSchedulerAcquisitionFencingError(cause, a)
			var typed *SchedulerAcquisitionFencedError
			matched := errors.As(got, &typed)
			if matched != (fault == "valid") {
				t.Fatalf("original error evidence misclassified %s: %v", fault, got)
			}
			if fault == "valid" && !errors.Is(got, executor.ErrLeaseLost) {
				t.Fatal("validated refusal lost typed lease loss")
			}
			if strings.Contains(got.Error(), a.Lease.Token) {
				t.Fatal("diagnostic exposed bearer")
			}
		})
	}
}
func TestSchedulerFencing_PublicRefusalShape(t *testing.T) {
	raw := []byte(`{"error_kind":"dispatch_lifecycle_fenced","reason":"acquisition_required","task_id":"task"}`)
	if _, e := DecodeSchedulerTaskAuthorityRefusal(raw); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{`null`, `{}`, strings.TrimSuffix(string(raw), "}") + `,"acquisition_id":"A"}`, strings.Replace(string(raw), `"acquisition_required"`, `"manual_override"`, 1)} {
		if _, e := DecodeSchedulerTaskAuthorityRefusal([]byte(bad)); e == nil {
			t.Fatal("public refusal conferred acquisition authority", bad)
		}
	}
}
