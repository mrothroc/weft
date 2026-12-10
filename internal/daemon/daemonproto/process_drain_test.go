package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestDecodeWorkerFailNoEngineLaunch(t *testing.T) {
	const proof = `{"state":"proven_drained","evidence":[],"reason":"no_engine_launch"}`
	for _, arm := range []struct {
		name, member string
		valid        bool
	}{
		{"marked_empty", proof, true},
		{"missing_evidence", `{"state":"proven_drained","reason":"no_engine_launch"}`, false},
		{"null_evidence", `{"state":"proven_drained","evidence":null,"reason":"no_engine_launch"}`, false},
		{"unmarked_empty", `{"state":"proven_drained","evidence":[]}`, false},
		{"marked_unknown", `{"state":"unknown","evidence":[],"reason":"no_engine_launch"}`, false},
		{"marked_nonempty", `{"state":"proven_drained","evidence":[{"nonce":"n","not_started":true,"drain_known":true}],"reason":"no_engine_launch"}`, false},
		{"duplicate", strings.Replace(proof, `"state":`, `"state":"unknown","state":`, 1), false},
	} {
		t.Run(arm.name, func(t *testing.T) {
			got, err := public.DecodeWorkerFailParams([]byte(`{"lease_token":"token","process_drain":` + arm.member + `}`))
			if (err == nil) != arm.valid {
				t.Fatalf("decode error=%v, want valid=%t", err, arm.valid)
			}
			if arm.valid && (got.ProcessDrain == nil || got.ProcessDrain.Reason != "no_engine_launch" || got.ProcessDrain.Evidence == nil) {
				t.Fatalf("proof lost in decoded Fail: %+v", got.ProcessDrain)
			}
		})
	}
	if _, err := public.DecodeWorkerEscalateParams([]byte(`{"lease_token":"token","process_drain":` + proof + `}`)); err == nil {
		t.Error("Escalate accepted pre-launch Fail proof")
	}
	loss := `{"loss":{"execution_id":"execution","task_id":"task","lease":{"lease_token":"token","lease_generation":"1"},"reason":"expired","observed_at":"2026-10-31T12:00:00Z"},"process_drain":`
	if _, err := public.DecodeWorkerLeaseLostParams([]byte(loss + `{"state":"unknown","evidence":[]}}`)); err != nil {
		t.Fatalf("valid lease loss control rejected: %v", err)
	}
	if _, err := public.DecodeWorkerLeaseLostParams([]byte(loss + proof + `}`)); err == nil {
		t.Error("lease loss accepted pre-launch Fail proof")
	}
	if _, err := public.DecodeProcessDrain([]byte(proof)); err == nil {
		t.Error("ordinary process proof decoder accepted pre-launch Fail proof")
	}
}

func TestProcessDrainEnvelopesAndOldPeers(t *testing.T) {
	d := &public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}
	for _, value := range []any{public.WorkerFailParams{LeaseToken: "token", Reason: "EXECUTION_TIMEOUT", ProcessDrain: d}, public.WorkerEscalateParams{LeaseToken: "token", ProcessDrain: d}, public.WorkerLeaseLostParams{ProcessDrain: d}} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		if _, ok := fields["process_drain"]; !ok {
			t.Fatalf("custom marshaler lost evidence: %s", raw)
		}
	}
	raw, _ := json.Marshal(public.WorkerFailParams{LeaseToken: "token", Reason: "EXECUTION_TIMEOUT"})
	if _, err := public.DecodeWorkerFailParams(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := public.DecodeWorkerFailParams([]byte(`{"lease_token":"token","reason":"x","process_drain":null}`)); err == nil {
		t.Fatal("explicit null evidence accepted")
	}
	if _, err := DecodeWorkerListParams([]byte(`null`)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	raw, _ = json.Marshal(WorkerListResult{Workers: []WorkerListItem{}, ObservedAt: &now})
	if _, err := DecodeWorkerListResult(raw, true); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeWorkerListResult([]byte(`{"workers":[]}`), true); err == nil {
		t.Fatal("missing requested observation accepted")
	}
	if _, err := DecodeWorkerListResult([]byte(`{"workers":[]}`), false); err != nil {
		t.Fatal(err)
	}
}

func TestProcessDrainListingOppositeStrictCompatibility(t *testing.T) {
	type oldItem struct {
		WorkerID string `json:"worker_id"`
	}
	type oldResult struct {
		Workers []oldItem `json:"workers"`
	}
	plain, _ := json.Marshal(WorkerListResult{Workers: []WorkerListItem{{WorkerID: "worker"}}})
	var old oldResult
	if err := jsonstrict.Decode(plain, &old); err != nil {
		t.Fatal("new provider broke old non-opted reader", err)
	}
	now := time.Now().UTC()
	opted, _ := json.Marshal(WorkerListResult{Workers: []WorkerListItem{{WorkerID: "worker", ProcessDrainMode: "hold_v1"}}, ObservedAt: &now})
	if err := jsonstrict.Decode(opted, &old); err == nil {
		t.Fatal("fixture old reader unexpectedly accepted opt-in response")
	}
	if _, err := DecodeWorkerListResult(plain, false); err != nil {
		t.Fatal("new reader broke old plain provider", err)
	}
	var oldParams struct{}
	if err := jsonstrict.Decode([]byte(`{"include_process_drains":true}`), &oldParams); err == nil {
		t.Fatal("old request decoder unexpectedly tolerates new flag")
	}
}

func listingFrame(entries string) []byte {
	return []byte(`{"workers":[{"worker_id":"worker","process_drain_mode":"hold_v1","process_drains":[` + entries + `]}],"observed_at":"2026-10-31T12:00:00Z"}`)
}

func heldStatusFrame() string {
	return `{"provider":"provider","task_id":"task","lease_id":"fingerprint","state":"held_unknown","observed_at":"2026-10-31T12:00:00Z","held_at":"2026-10-31T11:00:00Z","drain":{"state":"unknown","evidence":[]},"hold_id":"hold","hold_revision":1,"execution_correlation":"unavailable"}`
}

func TestWorkerListProcessDrainEntriesValidateIndependently(t *testing.T) {
	good := heldStatusFrame()
	for _, bad := range []string{
		"null", `{"state":"held_unknown"}`,
		strings.TrimSuffix(good, "}") + `,"secret_extra":"secret-canary"}`,
		strings.TrimSuffix(good, "}") + `,"secret-canary":true}`,
		strings.TrimSuffix(good, "}") + `,"task_id":"secret-canary"}`,
		strings.Replace(good, `"state":"unknown"`, `"state":"unknown","state":"secret-canary"`, 1),
		strings.Replace(good, `"evidence":[]`, `"evidence":"secret-canary"`, 1),
		strings.Replace(good, `"hold_revision":1`, `"hold_revision":"secret-canary"`, 1),
	} {
		// Index zero must be represented, not swallowed by omitempty.
		got, err := DecodeWorkerListResult(listingFrame(bad+","+good), true)
		if err != nil {
			t.Fatalf("one malformed entry hid a healthy sibling: %v", err)
		}
		statuses := got.Workers[0].ProcessDrains
		if len(statuses) != 2 || statuses[0].State != "invalid_entry" || statuses[1].State != "held_unknown" {
			t.Fatalf("wrong projection: %+v", statuses)
		}
		raw, err := json.Marshal(statuses[0])
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["entry_index"]) != "0" || string(fields["entry_error"]) != `"invalid_process_drain_entry"` {
			t.Fatalf("missing visible diagnostic: %s", raw)
		}
		if strings.Contains(string(raw), "secret-canary") || fields["hold_id"] != nil || fields["execution_id"] != nil {
			t.Fatalf("diagnostic leaked raw data or authority: %s", raw)
		}
		if _, err := public.DecodeWorkerProcessDrainStatus(raw); err != nil {
			t.Fatal("host produced invalid diagnostic", err)
		}
	}
}

func TestWorkerListRejectsProviderDiagnostic(t *testing.T) {
	diagnostic := `{"provider":"provider","task_id":"","lease_id":"","state":"invalid_entry","observed_at":"2026-10-31T12:00:00Z","execution_correlation":"unavailable","entry_error":"invalid_process_drain_entry","entry_index":0}`
	if _, err := DecodeWorkerListResult(listingFrame(diagnostic), true); err == nil {
		t.Fatal("provider impersonated the host diagnostic producer")
	}
}

func TestWorkerListRetainsStrictOuterBoundary(t *testing.T) {
	good := string(listingFrame(heldStatusFrame()))
	for _, bad := range []string{
		strings.TrimSuffix(good, "}") + `,"secret_extra":"secret-canary"}`,
		strings.TrimSuffix(good, "}") + `,"secret-canary":true}`,
		strings.TrimSuffix(good, "}") + `,"workers":[]}`,
		strings.Replace(good, `"worker_id":"worker"`, `"worker_id":"worker","worker_id":"other"`, 1),
		strings.Replace(good, `"worker_id":"worker"`, `"worker_id":"worker","Worker_ID":"other"`, 1),
		strings.Replace(good, `"process_drains":[`+heldStatusFrame()+"]", `"process_drains":{}`, 1),
		good + "{}", "null", good[:len(good)-1],
	} {
		_, err := DecodeWorkerListResult([]byte(bad), true)
		if err == nil {
			t.Fatal("accepted broken outer listing")
		}
		if strings.Contains(err.Error(), "secret-canary") {
			t.Fatal("raw provider data in read error")
		}
	}
	if _, err := DecodeWorkerListResult([]byte(good), false); err == nil {
		t.Fatal("accepted unsolicited detail")
	}
}

func TestWorkerListPreservesOtherWorkersAndProviderMemberRefusal(t *testing.T) {
	raw := `{"workers":[{"worker_id":"broken","process_drain_mode":"hold_v1","process_drains":[null]},{"worker_id":"healthy","process_drain_mode":"hold_v1","process_drains":[` + heldStatusFrame() + `]}],"observed_at":"2026-10-31T12:00:00Z"}`
	got, err := DecodeWorkerListResult([]byte(raw), true)
	if err != nil || len(got.Workers) != 2 || got.Workers[0].ProcessDrains[0].State != "invalid_entry" || got.Workers[1].ProcessDrains[0].State != "held_unknown" {
		t.Fatalf("lost healthy worker: %+v/%v", got, err)
	}
	// Even a malformed diagnostic claim belongs to the provider-refusal branch.
	if _, err := DecodeWorkerListResult(listingFrame(`{"state":"invalid_entry"}`+","+heldStatusFrame()), true); err == nil {
		t.Fatal("provider diagnostic impersonation was normalized")
	}
}
