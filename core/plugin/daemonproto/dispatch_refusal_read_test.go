package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDispatchRefusalReadRequiresExactEvidence(t *testing.T) {
	p := DispatchRefusalReadParams{Version: 1, Placement: "edge", RunID: "run", Namespace: "ledger", ProviderAdmissionKey: "key", RequestDigest: strings.Repeat("0", 64)}
	raw, err := json.Marshal(DispatchRefusalReadResult{Identity: p, Decision: "refused", DecisionDigest: strings.Repeat("b", 64), FinalForOccurrence: true, Session: "inactive", Lease: "inactive"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeDispatchRefusalReadResult(raw, p); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{`"version":1`, `"version":2`},
		{`"run_id":"run"`, `"run_id":"other"`},
		{`"lease":"inactive"`, `"lease":"active","lease":"inactive"`},
		{`"lease":"inactive"`, `"lease":null`},
		{`"session"`, `"SESSION"`},
		{`"final_for_occurrence":true,`, ``},
		{`"decision"`, `"extra":true,"decision"`},
		{`"decision_digest"`, `"bad_digest"`},
	} {
		changed := strings.Replace(string(raw), pair[0], pair[1], 1)
		if _, err := DecodeDispatchRefusalReadResult([]byte(changed), p); err == nil {
			t.Errorf("accepted %s", changed)
		}
	}
}
