package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/jsonstrict"
)

func TestProcessDrainStrictProof(t *testing.T) {
	good := ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "launch", NotStarted: true, DrainKnown: true, Owned: []execproc.ProcessIdentity{}}}}
	raw, _ := json.Marshal(good)
	if _, err := DecodeProcessDrain(raw); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`null`, `{}`, `{"state":"proven_drained","evidence":[]}`, `{"state":"unknown","evidence":null}`, `{"state":"proven_drained","evidence":[{"nonce":"n","joined":false,"drain_known":true}]}`, `{"state":"unknown","evidence":[],"hold_id":"not-in-slice-3"}`} {
		if _, err := DecodeProcessDrain([]byte(raw)); err == nil {
			t.Errorf("accepted invalid aggregate %s", raw)
		}
	}
	unknown := []byte(`{"state":"unknown","evidence":[],"reason":"unavailable"}`)
	if _, err := DecodeProcessDrain(unknown); err != nil {
		t.Fatal(err)
	}
	var old struct {
		Reason string `json:"reason"`
	}
	if err := jsonstrict.Decode([]byte(`{"reason":"EXECUTION_TIMEOUT","process_drain":{"state":"unknown","evidence":[]}}`), &old); err == nil {
		t.Fatal("old strict decoder accepted new evidence")
	}
}

func TestProcessDrainStatusCorrelationAndHostDiagnostic(t *testing.T) {
	held := `{"provider":"provider","task_id":"task","lease_id":"fingerprint","state":"held_unknown","observed_at":"2026-10-31T12:00:00Z","held_at":"2026-10-31T11:00:00Z","drain":{"state":"unknown","evidence":[]},"hold_id":"hold","hold_revision":1,"execution_correlation":"unavailable"}`
	if _, err := DecodeWorkerProcessDrainStatus([]byte(held)); err != nil {
		t.Fatal("unavailable correlation must remain listable", err)
	}
	available := strings.Replace(held, `"execution_correlation":"unavailable"`, `"execution_correlation":"available","execution_id":"execution"`, 1)
	if _, err := DecodeWorkerProcessDrainStatus([]byte(available)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(held, `,"execution_correlation":"unavailable"`, "", 1),
		strings.TrimSuffix(held, "}") + `,"execution_id":""}`,
		strings.TrimSuffix(held, "}") + `,"execution_id":null}`,
		strings.Replace(held, `"execution_correlation":"unavailable"`, `"execution_correlation":"available"`, 1),
		strings.Replace(held, `"hold_revision":1`, `"hold_revision":0`, 1),
		strings.Replace(held, `"hold_revision":1`, `"hold_revision":18446744073709551615`, 1),
		strings.TrimSuffix(held, "}") + `,"entry_index":null}`,
	} {
		if _, err := DecodeWorkerProcessDrainStatus([]byte(bad)); err == nil {
			t.Fatal("accepted contradictory correlation/hold")
		}
	}
	legacy := `{"provider":"provider","task_id":"task","execution_id":"execution","lease_id":"fingerprint","state":"legacy_unproven_settle","observed_at":"2026-10-31T12:00:00Z","drain":{"state":"unknown","evidence":[]}}`
	if _, err := DecodeWorkerProcessDrainStatus([]byte(legacy)); err != nil {
		t.Fatal("old persisted legacy marker broke", err)
	}
	for _, correlation := range []string{"", "unavailable"} {
		bad := strings.TrimSuffix(legacy, "}") + `,"execution_correlation":"` + correlation + `"}`
		if _, err := DecodeWorkerProcessDrainStatus([]byte(bad)); err == nil {
			t.Fatal("only omitted old legacy correlation may be inferred")
		}
	}
	diagnostic := `{"provider":"unavailable","task_id":"","lease_id":"","state":"invalid_entry","observed_at":"2026-10-31T12:00:00Z","execution_correlation":"unavailable","entry_error":"invalid_process_drain_entry","entry_index":0}`
	if _, err := DecodeWorkerProcessDrainStatus([]byte(diagnostic)); err != nil {
		t.Fatal("host diagnostic rejected", err)
	}
	for _, bad := range []string{
		strings.Replace(diagnostic, `"entry_index":0`, `"entry_index":null`, 1),
		strings.TrimSuffix(diagnostic, "}") + `,"hold_id":"forged","hold_revision":1}`,
		strings.TrimSuffix(diagnostic, "}") + `,"drain":{"state":"unknown","evidence":[]}}`,
		strings.TrimSuffix(diagnostic, "}") + `,"execution_id":""}`,
	} {
		if _, err := DecodeWorkerProcessDrainStatus([]byte(bad)); err == nil {
			t.Fatal("accepted actionable or incomplete diagnostic")
		}
	}
}
